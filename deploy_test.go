package main

import (
	"debug/buildinfo"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
)

// fakeHost answers ssh as a host in the given state would, and keeps the
// binary it receives. make integration uses a real one.
func (f *fixture) fakeHost(state string) (binary string) {
	f.Helper()
	at := filepath.Join(f.root, "host")
	f.write(filepath.Join(at, "state"), state)
	ssh := filepath.Join(f.root, "bin", "ssh")
	f.write(ssh, `#!/bin/sh
case "$*" in
*"Reports the state"*) cat "`+at+`/state" ;;
*"Unpacks the binary"*) gzip -dc >"`+at+`/binary" ;;
*"Switches to the version"*) echo "it is running" ;;
esac
`)
	if err := os.Chmod(ssh, 0o755); err != nil {
		f.Fatal(err)
	}
	return filepath.Join(at, "binary")
}

func withService(t *testing.T) *fixture {
	f := newFixture(t)
	f.commit("svc", map[string]string{
		"go.mod":          "module example.test/x/svc\n\ngo 1.27\n",
		"cmd/svc/main.go": "package main\n\nimport \"os\"\n\nfunc main() { println(os.Getenv(\"NOTIFY_SOCKET\")) }\n",
		"Dockerfile":      "FROM scratch\nCMD [\"serve\", \"-config\", \"/etc/svc/svc.toml\"]\n",
	})
	f.tag("svc", "v0.1.0")
	return f
}

const freshHost = "missing=\nmachine=x86_64\ncurrent=\nactive=inactive\nunit=not-found\nconfig=yes\n"

func TestDeploy(t *testing.T) {
	f := withService(t)
	binary := f.fakeHost(freshHost)
	plan, err := f.run("deploy", "svc", "v0.1.0", "host")
	if err != nil {
		t.Fatal(err)
	}
	contains(t, plan, "built from the tag for linux/amd64", "svc.service runs svc serve -config /etc/svc/svc.toml", "Nothing was changed")
	if _, err := os.Stat(binary); err == nil {
		t.Error("the plan uploaded something")
	}
	out, err := f.run("deploy", "svc", "v0.1.0", "host", "-yes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "it is running")
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	if info.Main.Version != "v0.1.0" || !slices.ContainsFunc(info.Settings, func(s debug.BuildSetting) bool { return s.Key == "GOARCH" && s.Value == "amd64" }) {
		t.Errorf("uploaded %v", info)
	}

	f.fakeHost("machine=x86_64\ncurrent=v0.1.0\nactive=active\nunit=loaded\nmanaged=yes\nconfig=yes\nuploaded=yes\n")
	out, err = f.run("deploy", "svc", "v0.1.0", "host", "-yes")
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "already runs")
}

func TestDeployRefuses(t *testing.T) {
	f := withService(t)
	f.commit("lib", map[string]string{"go.mod": "module example.test/x/lib\n\ngo 1.27\n"})
	f.tag("lib", "v0.1.0")
	f.commit("mute", map[string]string{"go.mod": "module example.test/x/mute\n\ngo 1.27\n", "cmd/mute/main.go": "package main\n\nfunc main() {}\n"})
	f.tag("mute", "v0.1.0")
	f.git(f.dir("svc"), "tag", "v0.2.0")
	for _, c := range []struct{ state, name, version, want string }{
		{"missing=systemctl\nmachine=x86_64\n", "svc", "v0.1.0", "lacks systemctl"},
		{"machine=riscv64\n", "svc", "v0.1.0", "riscv64 machine"},
		{"machine=x86_64\nunit=not-found\n", "svc", "v0.1.0", "no /etc/svc/svc.toml"},
		{"machine=x86_64\nunit=loaded\nconfig=yes\n", "svc", "v0.1.0", "leaves it alone"},
		{freshHost, "svc", "v0.2.0", "origin does not"},
		{freshHost, "svc", "v0.3.0", "not released; the latest version is v0.2.0"},
		{freshHost, "mute", "v0.1.0", "cannot tell systemd"},
		{freshHost, "lib", "v0.1.0", "no command cmd/lib"},
	} {
		f.fakeHost(c.state)
		if _, err := f.run("deploy", c.name, c.version, "host", "-yes"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("deploy %s %s: err = %v, want %q", c.name, c.version, err, c.want)
		}
	}
	for _, args := range [][]string{{"svc", "v0.1.0"}, {"svc", "0.1.0", "host"}, {"../svc", "v0.1.0", "host"}, {"gone", "v0.1.0", "host"}, {"svc", "v0.1.0", ""}} {
		if _, err := f.run(append([]string{"deploy"}, args...)...); !errors.Is(err, errUsage) {
			t.Errorf("deploy %q: err = %v", args, err)
		}
	}
}

func TestServiceArgs(t *testing.T) {
	for dockerfile, want := range map[string]string{
		"": "-config /etc/svc/svc.toml",
		"CMD [\"a\"]\nFROM x\nCMD [\"serve\", \"-config\", \"/x.toml\"]\n": "serve -config /x.toml",
		"CMD serve\n":             "",
		"CMD [\"$(reboot)\"]\n":   "",
		"CMD [\"a b\", \"%n\"]\n": "",
	} {
		args, err := serviceArgs("svc", dockerfile)
		if got := strings.Join(args, " "); got != want || (err == nil) != (want != "") {
			t.Errorf("serviceArgs(%q) = %q, %v; want %q", dockerfile, got, err, want)
		}
	}
}
