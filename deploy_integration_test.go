//go:build integration

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// service is a program whose behavior depends on its version.
const service = `package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"
)

const mode = %q

func main() {
	config := flag.String("config", "", "")
	flag.Parse()
	text, err := os.ReadFile(*config)
	if err != nil || mode == "crash" {
		fmt.Println("boom", err)
		os.Exit(1)
	}
	if mode == "crash later" {
		time.AfterFunc(4*time.Second, func() { os.Exit(3) })
	}
	http.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if mode == "unready" {
			w.WriteHeader(503)
		}
	})
	http.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, mode, " ", string(text), os.Getenv("EXTRA")) })
	panic(http.ListenAndServe("127.0.0.1:8080", nil))
}
`

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(p []byte) (int, error) { return w(p) }

func TestIntegrationDeploy(t *testing.T) {
	config := os.Getenv("TUG_TEST_SSH_CONFIG")
	if config == "" {
		t.Skip("run make integration")
	}
	timeout := startTimeout
	startTimeout = 25
	defer func() { startTimeout = timeout }()
	f := newFixture(t)
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(f.root, "bin", "ssh")
	f.write(wrapper, fmt.Sprintf("#!/bin/sh\nexec %s -F %s \"$@\"\n", ssh, config))
	if err := os.Chmod(wrapper, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, mode := range []string{"good", "crash", "crash later", "unready", "better"} {
		f.commit("svc", map[string]string{
			"go.mod":          "module example.test/x/svc\n\ngo 1.27\n",
			"cmd/svc/main.go": fmt.Sprintf(service, mode),
		})
		f.tag("svc", fmt.Sprintf("v0.%d.0", i+1))
	}
	host := func(script string) string {
		t.Helper()
		text, err := exec.Command(wrapper, "testhost", "sudo sh -c "+quote(script)).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", script, err, text)
		}
		return strings.TrimSpace(string(text))
	}
	deploy := func(version string, args ...string) (string, error) {
		return f.run(append([]string{"deploy", "svc", version, "testhost", "-ready", "http://127.0.0.1:8080/readyz"}, args...)...)
	}
	refused := func(want string) func(string, error) {
		return func(out string, err error) {
			t.Helper()
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want %q\n%s", err, want, out)
			}
		}
	}
	serves := func(want string) {
		t.Helper()
		if got := host("curl -sS 127.0.0.1:8080"); got != want {
			t.Errorf("the service answers %q, want %q", got, want)
		}
	}

	refused("sudo")(f.run("deploy", "svc", "v0.1.0", "nosudohost"))
	refused("no /etc/svc/svc.toml")(deploy("v0.1.0", "-yes"))
	host("mkdir /etc/svc && echo hello > /etc/svc/svc.toml && chmod 600 /etc/svc/svc.toml && echo EXTRA=env > /etc/svc/svc.env")
	refused("cannot read /etc/svc/svc.toml")(deploy("v0.1.0", "-yes"))
	host("chgrp svc /etc/svc/svc.toml && chmod 640 /etc/svc/svc.toml")

	refused("stopped, since no version ran before")(deploy("v0.2.0", "-yes"))
	if got := host("systemctl is-active svc; ls /opt/svc"); strings.Contains(got, "current") || !strings.HasPrefix(got, "inactive") {
		t.Errorf("after a failed first deployment:\n%s", got)
	}

	plan, err := deploy("v0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	contains(t, plan, "now       not deployed", "already on the host", "Nothing was changed")
	out, err := deploy("v0.1.0", "-yes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "svc v0.1.0 is running")
	serves("good hello\nenv")
	if got := host("ps -o user= -C svc; systemctl is-enabled svc"); got != "svc\nenabled" {
		t.Errorf("runs as and is %q", got)
	}
	out, err = deploy("v0.1.0", "-yes")
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "already runs")

	for _, version := range []string{"v0.2.0", "v0.3.0", "v0.4.0"} {
		refused("v0.1.0 is running again")(deploy(version, "-yes"))
		serves("good hello\nenv")
	}
	plan, err = deploy("v0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	contains(t, plan, "now       v0.1.0", "built from the tag", "restart svc")
	out, err = deploy("v0.5.0", "-yes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "after v0.1.0")
	serves("better hello\nenv")

	// Going back needs no build.
	out, err = deploy("v0.1.0", "-yes")
	if err != nil || strings.Contains(out, "Building") {
		t.Fatalf("%v\n%s", err, out)
	}
	serves("good hello\nenv")

	// The host completes a rollback after the connection broke.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = run(ctx, []string{"deploy", "svc", "v0.2.0", "testhost", "-yes", "-C", f.work}, writerFunc(func(p []byte) (int, error) {
		if strings.HasPrefix(string(p), "Starting") {
			time.AfterFunc(3*time.Second, cancel)
		}
		return len(p), nil
	}))
	refused("by itself")("", err)
	host("flock -w 40 /opt/svc/lock true")
	serves("good hello\nenv")

	host("systemctl cat ssh >/dev/null && mkdir -p /etc/other && touch /etc/other/other.toml && printf '[Service]\\nExecStart=/bin/sleep 1000\\n' > /etc/systemd/system/other.service && systemctl daemon-reload")
	f.commit("other", map[string]string{"go.mod": "module example.test/x/other\n\ngo 1.27\n", "cmd/other/main.go": "package main\n\nfunc main() {}\n"})
	f.tag("other", "v0.1.0")
	refused("leaves it alone")(f.run("deploy", "other", "v0.1.0", "testhost", "-yes"))
}
