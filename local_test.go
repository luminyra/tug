package main

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeService gets ready as srv's services do, and as ward answers the calls
// of tug's.
const fakeService = `package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

func main() {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	fmt.Println("args", os.Args[1:])
	if filepath.Base(os.Args[0]) == "ward" {
		http.HandleFunc("POST /v1/apps", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{\"appId\":\"app-1\"}") })
		http.HandleFunc("GET /v1/apps/app-1", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{}") })
		http.HandleFunc("POST /v1/apps/app-1/secretKeys", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{\"secret\":\"sk_1\"}") })
		l, err := net.Listen("tcp", os.Getenv("FAKE_WARD"))
		if err != nil {
			panic(err)
		}
		go http.Serve(l, nil)
	}
	conn, err := net.Dial("unixgram", os.Getenv("NOTIFY_SOCKET"))
	if err != nil {
		panic(err)
	}
	conn.Write([]byte("READY=1"))
	<-stop
}
`

func withPlatform(t *testing.T) (*fixture, *local, *bytes.Buffer) {
	f := newFixture(t)
	docker := filepath.Join(f.root, "bin", "docker")
	f.write(docker, "#!/bin/sh\necho \"$*\" >>\""+f.root+"/docker.log\"\n")
	if err := os.Chmod(docker, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ward", "weir"} {
		f.write(filepath.Join(f.dir(name), "go.mod"), "module example.test/x/"+name+"\n\ngo 1.27\n")
		f.write(filepath.Join(f.dir(name), "cmd", name, "main.go"), fakeService)
	}
	f.write(filepath.Join(f.dir("weir"), "Dockerfile"), "CMD [\"serve\", \"-config\", \"/etc/weir/weir.toml\"]\n")
	f.write(filepath.Join(f.work, "go.work"), "go 1.27\n\nuse (\n\t./ward\n\t./weir\n)\n")
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	free.Close()
	t.Setenv("FAKE_WARD", address)
	var out bytes.Buffer
	l := f.local(&out, address)
	t.Cleanup(func() {
		for _, s := range localServices {
			if err := l.stop(s.name); err != nil {
				t.Error(err)
			}
		}
	})
	return f, l, &out
}

func (f *fixture) local(out *bytes.Buffer, ward string) *local {
	f.Helper()
	l, err := newLocal(f.work, out)
	if err != nil {
		f.Fatal(err)
	}
	l.ward = "http://" + ward
	return l
}

func (f *fixture) read(file string) string {
	f.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		f.Fatal(err)
	}
	return string(data)
}

func TestUp(t *testing.T) {
	f, l, out := withPlatform(t)
	pid := func(name string) int {
		t.Helper()
		p := l.running(name)
		if p == nil {
			t.Fatalf("%s does not run", name)
		}
		return p.PID
	}
	up := func(names ...string) {
		t.Helper()
		// Each command reads what the one before it kept.
		l = f.local(out, strings.TrimPrefix(l.ward, "http://"))
		if err := l.up(t.Context(), names); err != nil {
			t.Fatal(err)
		}
	}

	up()
	contains(t, f.read(filepath.Join(f.root, "docker.log")), "compose up --detach --wait")
	contains(t, f.read(filepath.Join(f.work, "compose.yaml")), "postgres:")
	contains(t, f.read(l.in("weir", "weir.toml")), `"app-1" = "sk_1"`)
	contains(t, f.read(l.in("weir", "log")), "args [serve -config "+l.in("weir", "weir.toml")+"]")
	contains(t, f.read(l.in("ward", "ward.toml")), "BEGIN PRIVATE KEY", l.secrets["admin_token"])
	if info, err := os.Stat(filepath.Join(l.dir, "secrets.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("secrets.json: %v, %v", info, err)
	}
	ward, weir := pid("ward"), pid("weir")

	f.write(filepath.Join(f.work, "compose.yaml"), "mine")
	up("weir")
	if pid("ward") != ward || pid("weir") != weir {
		t.Error("services that did not change were restarted")
	}
	if f.read(filepath.Join(f.work, "compose.yaml")) != "mine" {
		t.Error("compose.yaml was replaced")
	}

	f.write(l.in("weir", "weir.toml"), "edited = true\n")
	up()
	if pid("ward") != ward || pid("weir") == weir {
		t.Error("a new configuration has to restart its service alone")
	}
	contains(t, f.read(l.in("weir", "weir.toml")), "edited")

	weir = pid("weir")
	f.write(filepath.Join(f.dir("weir"), "cmd/weir/main.go"), "package main\n\nfunc main() { panic(\"boom\") }\n")
	err := l.up(t.Context(), nil)
	if err == nil {
		t.Fatal("a service that exits is no error")
	}
	contains(t, err.Error(), "weir exited", "boom")
	if l.running("weir") != nil || pid("ward") != ward {
		t.Error("weir runs, or ward was restarted")
	}
	f.write(filepath.Join(f.dir("weir"), "cmd/weir/main.go"), "package main\n\nfunc main() { x }\n")
	if err := l.up(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "weir: go build") {
		t.Errorf("err = %v, want the compiler's", err)
	}

	list, err := f.run("ps")
	if err != nil {
		t.Fatal(err)
	}
	contains(t, list, "ward     pid ", "weir     stopped")
	if list, err = f.run("down"); err != nil {
		t.Fatal(err)
	}
	contains(t, list, "ward     stopped")
}

func TestUpRefuses(t *testing.T) {
	f, l, _ := withPlatform(t)
	for _, args := range [][]string{{"up", "gone"}, {"down", "gone"}, {"ps", "ward"}, {"up", "-x"}} {
		if _, err := f.run(args...); !errors.Is(err, errUsage) {
			t.Errorf("%q: err = %v", args, err)
		}
	}
	unlock, err := l.lock()
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"up", "down"} {
		if _, err := f.run(command); err == nil || !strings.Contains(err.Error(), "another tug") {
			t.Errorf("%s: err = %v, want that another runs", command, err)
		}
	}
	unlock()

	// The app is gone from ward, as with a new database.
	l.secrets["app"], l.secrets["app_key"] = "app-2", "sk_2"
	if err := l.up(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "does not have the app") {
		t.Errorf("err = %v, want that ward lacks the app", err)
	}
	f.write(filepath.Join(l.dir, "secrets.json"), "{")
	if _, err := f.run("ps"); err == nil {
		t.Error("broken secrets are no error")
	}
}

// Another process may have the ID of a service that ended.
func TestRunningChecksCommand(t *testing.T) {
	f, l, _ := withPlatform(t)
	f.write(l.in("ward", "process.json"), `{"pid":1}`)
	if l.running("ward") != nil {
		t.Error("process 1 passes for ward")
	}
}

func TestLocalConfigurations(t *testing.T) {
	f, l, _ := withPlatform(t)
	l.secrets["app"], l.secrets["app_key"] = "app-1", "sk_1"
	used := map[string]string{}
	for _, s := range localServices {
		if err := os.MkdirAll(l.in(s.name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := l.configure(s.name); err != nil {
			t.Fatal(err)
		}
		text := f.read(l.in(s.name, s.name+".toml"))
		_, port, _ := strings.Cut(strings.SplitN(s.address, "://", 2)[1], ":")
		contains(t, text, "127.0.0.1:"+port)
		for line := range strings.Lines(text) {
			key, value, _ := strings.Cut(strings.TrimSpace(line), " = ")
			switch key {
			case "addr", "address", "listen", "tcp", "ws":
				if s.name != "ward" && value == `"127.0.0.1:19080"` {
					continue // ward's, which bell, lark and weir call
				}
				if !strings.HasPrefix(value, `"127.0.0.1:`) {
					continue
				}
				if other := used[value]; other != "" {
					t.Errorf("%s and %s both listen on %s", other, s.name, value)
				}
				used[value] = s.name
			}
		}
	}
}
