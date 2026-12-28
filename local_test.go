package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

// fakeService gets ready as srv's services do.
const fakeService = `package main

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	fmt.Println("args", os.Args[1:])
	conn, err := net.Dial("unixgram", os.Getenv("NOTIFY_SOCKET"))
	if err != nil {
		panic(err)
	}
	conn.Write([]byte("READY=1"))
	<-stop
}
`

const projectText = `compose = "deploy/compose.yaml"

[services.auth]
template = "deploy/auth.toml"
address = "http://127.0.0.1:1"
setup = "deploy/setup.sh"

[services.x-card]
package = "cmd/card"
args = ["serve", "-config", "{config}"]
template = "deploy/card.toml"
after = ["auth"]

[services.own]
config = "deploy/own.toml"
`

// withProject is a repository with three services.
func withProject(t *testing.T) (*fixture, *local) {
	f := newFixture(t)
	docker := filepath.Join(f.root, "bin", "docker")
	f.write(docker, "#!/bin/sh\necho \"$*\" >>\""+f.root+"/docker.log\"\n")
	if err := os.Chmod(docker, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.work, "go.work")); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"go.mod":           "module example.test/x/shop\n\ngo 1.27\n",
		"cmd/auth/main.go": fakeService,
		"cmd/card/main.go": fakeService,
		"cmd/own/main.go":  fakeService,
		projectFile:        projectText,
		"deploy/auth.toml": "token = '{{secret \"admin_token\"}}'\nkey = \"\"\"\n{{ecKey \"signing_key\"}}\"\"\"\n",
		"deploy/card.toml": "app = '{{value \"app\"}}'\ndir = '{{dir}}'\n",
		"deploy/own.toml":  "mine = true\n",
		"deploy/setup.sh":  "[ -n \"$TUG_ADMIN_TOKEN\" ] || exit 1\necho \"app=${TUG_APP:-app}1\"\n",
	} {
		f.write(filepath.Join(f.work, name), text)
	}
	f.git(f.work, "init", "--quiet")
	l := f.local()
	t.Cleanup(func() {
		for _, name := range l.names() {
			if err := l.stop(name); err != nil {
				t.Error(err)
			}
		}
	})
	return f, l
}

func (f *fixture) local() *local {
	f.Helper()
	root, err := findRoot(f.work)
	if err != nil {
		f.Fatal(err)
	}
	p, err := readProject(root)
	if err != nil {
		f.Fatal(err)
	}
	l, err := newLocal(p, new(bytes.Buffer))
	if err != nil {
		f.Fatal(err)
	}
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
	f, l := withProject(t)
	pid := func(name string) int {
		t.Helper()
		p := l.running(name)
		if p == nil {
			t.Fatalf("%s does not run", name)
		}
		return p.PID
	}
	up := func(args ...string) string {
		t.Helper()
		out, err := f.run(append([]string{"up"}, args...)...)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return out
	}

	// Those that it comes after start with it, and before it.
	contains(t, up("x-card"), "Building auth, x-card\n", "x-card  pid ", "own     stopped", "http://127.0.0.1:1\n")
	contains(t, f.read(filepath.Join(f.root, "docker.log")), "compose --file deploy/compose.yaml up --detach --wait")
	contains(t, f.read(l.in("auth", "auth.toml")), "BEGIN PRIVATE KEY", f.local().values["admin_token"])
	contains(t, f.read(l.in("x-card", "x-card.toml")), "app = 'app1'", l.in("x-card"))
	contains(t, f.read(l.in("x-card", "log")), "args [serve -config "+l.in("x-card", "x-card.toml")+"]")
	if info, err := os.Stat(filepath.Join(l.dir, "secrets.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("secrets.json: %v, %v", info, err)
	}
	if changed := f.git(f.work, "status", "--porcelain"); strings.Contains(changed, ".tug") {
		t.Errorf("git sees the secrets:\n%s", changed)
	}
	auth, card := pid("auth"), pid("x-card")
	snapshot, err := f.run("ps", "-json")
	if err != nil {
		t.Fatal(err)
	}
	var result struct{ Services []process }
	if err := json.Unmarshal([]byte(snapshot), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Services) != 3 || result.Services[0].PID != auth {
		t.Fatalf("wrong running process in %s", snapshot)
	}

	up()
	contains(t, f.read(l.in("own", "log")), "args [-config "+filepath.Join(l.root, "deploy/own.toml")+"]")
	if pid("auth") != auth || pid("x-card") != card {
		t.Error("services that did not change were restarted")
	}
	if f.local().values["app"] != "app11" {
		t.Error("the setup script does not get what it printed before")
	}

	own := pid("own")
	f.write(l.in("x-card", "x-card.toml"), "edited = true\n")
	f.write(filepath.Join(f.work, "deploy/own.toml"), "mine = false\n")
	up()
	if pid("auth") != auth || pid("x-card") == card || pid("own") == own {
		t.Error("a new configuration has to restart its service alone")
	}
	contains(t, f.read(l.in("x-card", "x-card.toml")), "edited")

	main := filepath.Join(f.work, "cmd/card/main.go")
	f.write(main, "package main\n\nfunc main() { panic(\"boom\") }\n")
	out, err := f.run("up")
	if err == nil {
		t.Fatal("a service that exits is no error")
	}
	contains(t, err.Error(), "x-card: it exited", "boom")
	contains(t, out, "x-card  stopped", "auth    pid ")
	f.write(main, "package main\n\nfunc main() { x }\n")
	if _, err := f.run("up"); err == nil || !strings.Contains(err.Error(), "x-card: go build") {
		t.Errorf("err = %v, want the compiler's", err)
	}

	if out, err = f.run("down"); err != nil {
		t.Fatal(err)
	}
	contains(t, out, "auth    stopped", "own     stopped")
}

func TestUpRefuses(t *testing.T) {
	f, l := withProject(t)
	for _, args := range [][]string{{"up", "gone"}, {"down", "gone"}, {"ps", "auth"}, {"up", "-x"}} {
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
	for script, want := range map[string]string{
		"echo no luck >&2; exit 1": "no luck",
		"echo hello":               "not name=value",
		"true":                     "no setup script printed app=",
	} {
		f.write(filepath.Join(f.work, "deploy/setup.sh"), script)
		if _, err := f.run("up", "x-card"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("setup %q: err = %v, want %q", script, err, want)
		}
	}
	f.write(filepath.Join(l.dir, "secrets.json"), "{")
	if _, err := f.run("ps"); err == nil {
		t.Error("broken secrets are no error")
	}
}

// Another process may have the ID of a service that ended.
func TestRunningChecksCommand(t *testing.T) {
	f, l := withProject(t)
	f.write(l.in("auth", "process.json"), `{"pid":1}`)
	if l.running("auth") != nil {
		t.Error("process 1 passes for auth")
	}
}

func TestReadProject(t *testing.T) {
	f := newFixture(t)
	for text, want := range map[string]string{
		"[services.a]\nafter = [\"b\"]\n[services.b]\nafter = [\"a\"]\n": "circle",
		"[services.a]\nafter = [\"c\"]\n":                                "not a service here",
		"[services.a]\nadress = \"x\"\n":                                 "unknown setting services.a.adress",
		"[services.a]\nconfig = \"/etc/a.toml\"\n":                       "inside the project",
		"[services.a]\nconfig = \"a\"\ntemplate = \"b\"\n":               "both config and template",
		"[services.a]\nargs = [\"a b\"]\n":                               "cannot pass",
		"[services.A]\n":                                                 "not the name",
		"[services":                                                      projectFile,
		"":                                                               "lists no services",
	} {
		f.write(filepath.Join(f.work, projectFile), text)
		if _, err := f.run("ps"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", text, err, want)
		}
	}
}

func TestFindRoot(t *testing.T) {
	f := newFixture(t)
	root, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(root, "alone/.git/x"), "")
	f.write(filepath.Join(root, "alone/cmd/x"), "")
	f.write(filepath.Join(root, "work/repo/.git/x"), "")
	f.write(filepath.Join(root, "work/own/"+projectFile), "")
	for from, want := range map[string]string{"alone/cmd": "alone", "work/repo": "work", "work/own": "work/own"} {
		t.Chdir(filepath.Join(root, from))
		if got, err := findRoot(""); err != nil || got != filepath.Join(root, want) {
			t.Errorf("from %s: %q, %v", from, got, err)
		}
	}
	t.Chdir(root)
	if got, err := findRoot(""); err == nil {
		t.Errorf("found %s", got)
	}
}

// The example for the Luminyra workspace has no two services on one port.
func TestLuminyraExample(t *testing.T) {
	f := newFixture(t)
	if err := os.CopyFS(filepath.Join(f.work, "tug/examples/luminyra"), os.DirFS("examples/luminyra")); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(f.work, projectFile), f.read("examples/luminyra/tug.toml"))
	l := f.local()
	l.values["app"], l.values["app_key"] = "app-1", "sk_1"
	l.values["beacon_mast_key"] = "mk_example"
	used := map[string]string{}
	for _, name := range l.names() {
		if err := os.MkdirAll(l.in(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := l.configure(l.Services[name]); err != nil {
			t.Fatal(err)
		}
		text := f.read(l.in(name, name+".toml"))
		var settings map[string]any
		if _, err := toml.Decode(text, &settings); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		address := l.Services[name].Address
		contains(t, text, "127.0.0.1"+address[strings.LastIndex(address, ":"):]+`"`)
		for line := range strings.Lines(text) {
			key, value, _ := strings.Cut(strings.TrimSpace(line), " = ")
			if !slices.Contains([]string{"addr", "address", "listen", "tcp", "ws"}, key) || !strings.HasPrefix(value, `"127.0.0.1:`) {
				continue
			}
			if value == `"127.0.0.1:19080"` && name != "ward" || value == `"127.0.0.1:1025"` {
				continue // ward's, which others call, and Mailpit's
			}
			if other := used[value]; other != "" {
				t.Errorf("%s and %s both listen on %s", other, name, value)
			}
			used[value] = name
		}
	}
}

func TestSnapshot(t *testing.T) {
	f := newFixture(t)
	f.write(filepath.Join(f.work, projectFile), `[services.web]
address = "https://user:secret@shop.example:8443/private?key=secret#other"
after = ["auth"]
args = ["serve"]
config = "private.toml"
[services.auth]
address = "file:///private"
`)
	// A monitoring process need not be able to read the secrets.
	f.write(filepath.Join(f.work, ".tug/secrets.json"), "{")
	f.write(filepath.Join(f.work, ".tug/auth/process.json"), `{"pid":1,"hash":"private"}`)
	out, err := f.run("ps", "-json")
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		ObservedAt time.Time       `json:"observedAt"`
		Services   json.RawMessage `json:"services"`
	}
	decoder := json.NewDecoder(strings.NewReader(out))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil || report.ObservedAt.IsZero() {
		t.Fatalf("invalid snapshot %q: %v", out, err)
	}
	want := `[{"name":"auth","pid":0},{"name":"web","pid":0,"address":"https://shop.example:8443","after":["auth"]}]`
	if string(report.Services) != want {
		t.Errorf("services = %s, want %s", report.Services, want)
	}
	if _, err := f.run("ps", "-json", "web"); !errors.Is(err, errUsage) {
		t.Errorf("ps -json accepted a service: %v", err)
	}
}
