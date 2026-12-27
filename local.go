package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"
)

// localFiles has the configuration that each service starts with on this
// machine, and the containers they need.
//
//go:embed local
var localFiles embed.FS

// localServices are the services that tug up knows, and where each is reached.
// The others look their callers up at ward, so it starts first.
var localServices = []struct{ name, address string }{
	{"ward", "http://localhost:18080"},
	{"bell", "http://127.0.0.1:18081"},
	{"till", "http://127.0.0.1:18082"},
	{"coffer", "http://127.0.0.1:18083"},
	{"mast", "http://127.0.0.1:18084"},
	{"crate", "http://127.0.0.1:18085"},
	{"murmur", "http://127.0.0.1:18086"},
	{"lark", "http://127.0.0.1:18087"},
	{"weir", "http://127.0.0.1:18088"},
	{"atoll", "http://127.0.0.1:18089"},
	{"berth", "http://127.0.0.1:18090"},
	{"pier", "ws://127.0.0.1:18093"},
	{"quay", "http://127.0.0.1:18000"},
}

const (
	readyTimeout = 90 * time.Second // as systemd has it
	stopTimeout  = 40 * time.Second // the services give themselves 30
)

// local is the services of a workspace on this machine.
type local struct {
	root    string
	dir     string // .tug in the workspace
	ward    string // where ward answers
	secrets map[string]string
	out     io.Writer
}

// process is what tug keeps of a service it started.
type process struct {
	PID  int    `json:"pid"`
	Hash string `json:"hash"` // of its binary, arguments and configuration
}

func newLocal(root string, out io.Writer) (*local, error) {
	// go finds the modules of go.work by their real paths.
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	l := &local{root: root, dir: filepath.Join(root, ".tug"), ward: localServices[0].address, secrets: map[string]string{}, out: out}
	data, err := os.ReadFile(filepath.Join(l.dir, "secrets.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &l.secrets); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(l.dir, "secrets.json"), err)
	}
	return l, nil
}

func (l *local) in(name string, file ...string) string {
	return filepath.Join(append([]string{l.dir, name}, file...)...)
}

// pick returns the named services in the order they start in, or without
// names all that the workspace has.
func (l *local) pick(names []string) ([]string, error) {
	var picked []string
	for _, s := range localServices {
		if len(names) == 0 {
			if _, err := os.Stat(filepath.Join(l.root, s.name, "cmd", s.name)); err == nil {
				picked = append(picked, s.name)
			}
		} else if slices.Contains(names, s.name) {
			picked = append(picked, s.name)
		}
	}
	for _, name := range names {
		if !slices.Contains(picked, name) {
			return nil, fmt.Errorf("%w: tug has no local configuration for %q", errUsage, name)
		}
	}
	return picked, nil
}

// up builds services from their working copies and runs them on this machine.
// Those that run already are replaced if their code or configuration changed.
func (l *local) up(ctx context.Context, names []string) error {
	names, err := l.pick(names)
	if err != nil {
		return err
	}
	if !slices.Contains(names, "ward") {
		names = append([]string{"ward"}, names...)
	}
	unlock, err := l.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := l.containers(ctx); err != nil {
		return err
	}

	fmt.Fprintf(l.out, "Building %s\n", strings.Join(names, ", "))
	built := make([]error, len(names))
	each(4, names, func(i int, name string) { built[i] = l.build(ctx, name) })
	if err := errors.Join(built...); err != nil {
		return err
	}
	if err := l.start(ctx, "ward"); err != nil {
		return err
	}
	if err := l.demoApp(ctx); err != nil {
		return err
	}
	rest := names[1:]
	// The configurations share secrets, so they are written one at a time.
	for _, name := range rest {
		if err := l.configure(name); err != nil {
			return err
		}
	}
	started := make([]error, len(rest))
	each(len(rest)+1, rest, func(i int, name string) { started[i] = l.start(ctx, name) })
	if err := l.ps(); err != nil {
		return err
	}
	return errors.Join(started...)
}

// lock keeps two commands from changing the same services at once.
func (l *local) lock() (unlock func() error, err error) {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(l.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(errors.New("another tug up or down is running here"), file.Close())
	}
	return file.Close, nil
}

// containers starts what the services need, with the workspace's
// compose.yaml, which tug writes if there is none.
func (l *local) containers(ctx context.Context) error {
	file := filepath.Join(l.root, "compose.yaml")
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		data, err := localFiles.ReadFile("local/compose.yaml")
		if err != nil {
			return err
		}
		if err := os.WriteFile(file, data, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(l.out, "Wrote %s\n", file)
	}
	fmt.Fprintln(l.out, "Starting the containers of compose.yaml")
	_, err := output(ctx, l.root, "docker", "compose", "up", "--detach", "--wait", "--quiet-pull")
	return err
}

// build compiles the working copy of a service against those of its
// libraries that go.work lists.
func (l *local) build(ctx context.Context, name string) error {
	if err := os.MkdirAll(l.in(name), 0o700); err != nil {
		return err
	}
	cmd := command(ctx, filepath.Join(l.root, name), "go", "build", "-trimpath", "-buildvcs=false", "-o", l.in(name, name+".new"), "./cmd/"+name)
	cmd.Env = append(cmd.Env, "GOWORK="+filepath.Join(l.root, "go.work"), "CGO_ENABLED=0")
	if text, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: go build: %w\n%s", name, err, text)
	}
	return os.Rename(l.in(name, name+".new"), l.in(name, name))
}

// configure writes the configuration of a service, unless it has one: then it
// may have been edited.
func (l *local) configure(name string) error {
	file := l.in(name, name+".toml")
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	t, err := template.New(name+".toml").Funcs(template.FuncMap{
		"secret":     l.secret,
		"signingKey": l.signingKey,
		"app":        func() string { return l.secrets["app"] },
		"appKey":     func() string { return l.secrets["app_key"] },
		"dir":        func() string { return l.in(name) },
	}).ParseFS(localFiles, "local/"+name+".toml")
	if err != nil {
		return err
	}
	var text bytes.Buffer
	if err := t.Execute(&text, nil); err != nil {
		return err
	}
	return os.WriteFile(file, text.Bytes(), 0o600)
}

// secret returns the 32 random bytes, in base64, that go by a name.
func (l *local) secret(name string) (string, error) {
	if l.secrets[name] == "" {
		key := make([]byte, 32)
		rand.Read(key)
		if err := l.keep(name, base64.StdEncoding.EncodeToString(key)); err != nil {
			return "", err
		}
	}
	return l.secrets[name], nil
}

// signingKey returns the key that ward signs its tokens with.
func (l *local) signingKey() (string, error) {
	if l.secrets["signing_key"] == "" {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return "", err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return "", err
		}
		if err := l.keep("signing_key", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))); err != nil {
			return "", err
		}
	}
	return l.secrets["signing_key"], nil
}

func (l *local) keep(name, value string) error {
	l.secrets[name] = value
	data, err := json.MarshalIndent(l.secrets, "", "  ")
	if err != nil {
		return err
	}
	file := filepath.Join(l.dir, "secrets.json")
	if err := os.WriteFile(file+".new", append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// demoApp makes the ward app whose users the other services serve, once.
func (l *local) demoApp(ctx context.Context) error {
	if app := l.secrets["app"]; app != "" && l.secrets["app_key"] != "" {
		err := l.askWard(ctx, http.MethodGet, "/v1/apps/"+app, "", nil)
		if err != nil {
			return fmt.Errorf("ward does not have the app that the configurations name; if its database is new, run tug down, delete %s and start again: %w", l.dir, err)
		}
		return nil
	}
	var app struct {
		ID string `json:"appId"`
	}
	if err := l.askWard(ctx, http.MethodPost, "/v1/apps", `{"name":"Demo"}`, &app); err != nil {
		return err
	}
	var key struct {
		Secret string `json:"secret"`
	}
	if err := l.askWard(ctx, http.MethodPost, "/v1/apps/"+app.ID+"/secretKeys", `{"readOnly":true}`, &key); err != nil {
		return err
	}
	if app.ID == "" || key.Secret == "" {
		return errors.New("ward made no app or no key for it")
	}
	if err := l.keep("app", app.ID); err != nil {
		return err
	}
	return l.keep("app_key", key.Secret)
}

// askWard calls ward's admin API.
func (l *local) askWard(ctx context.Context, method, path, body string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, l.ward+path, strings.NewReader(body))
	if err != nil {
		return err
	}
	token, err := l.secret("admin_token")
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	text, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("ward: %s %s: %s: %s", method, path, res.Status, bytes.TrimSpace(text))
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(text, into)
}

// start runs a service that was built, and returns once it says that it is
// ready. One that runs already as it would be started now is left alone.
func (l *local) start(ctx context.Context, name string) error {
	if err := l.configure(name); err != nil {
		return err
	}
	dockerfile, err := os.ReadFile(filepath.Join(l.root, name, "Dockerfile"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	args, err := serviceArgs(name, string(dockerfile))
	if err != nil {
		return err
	}
	if i := slices.Index(args, "-config"); i >= 0 && i+1 < len(args) {
		args[i+1] = l.in(name, name+".toml")
	}
	hash, err := l.hash(name, args)
	if err != nil {
		return err
	}
	old := l.running(name)
	if old != nil && old.Hash == hash {
		return nil
	}
	if old != nil {
		if err := l.stop(name); err != nil {
			return err
		}
	}

	// The path of a socket has to be short, which that of TMPDIR may not be.
	tmp, err := os.MkdirTemp("/tmp", "tug-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	socket := filepath.Join(tmp, "notify")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()

	// The log of the run before stays, which may tell why it ended.
	if err := os.Rename(l.in(name, "log"), l.in(name, "log.old")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	log, err := os.OpenFile(l.in(name, "log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(l.in(name, name), args...) // it outlives tug, so it has no context
	cmd.Dir = l.in(name)
	cmd.Env = append(os.Environ(), "NOTIFY_SOCKET="+socket)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	data, err := json.Marshal(process{cmd.Process.Pid, hash})
	if err == nil {
		err = os.WriteFile(l.in(name, "process.json"), data, 0o600)
	}
	if err != nil {
		_ = cmd.Process.Kill()
		return err
	}

	ready := make(chan struct{})
	go func() {
		message := make([]byte, 4096)
		for {
			n, err := conn.Read(message)
			if err != nil {
				return
			}
			if slices.Contains(strings.Split(string(message[:n]), "\n"), "READY=1") {
				close(ready)
				return
			}
		}
	}()
	timeout := time.NewTimer(readyTimeout)
	defer timeout.Stop()
	var why string
	select {
	case <-ready:
		return nil
	case <-exited:
		why = "exited"
	case <-timeout.C:
		why = "did not get ready within " + readyTimeout.String()
	case <-ctx.Done():
		return errors.Join(ctx.Err(), l.stop(name))
	}
	return errors.Join(fmt.Errorf("%s %s; the end of %s:\n%s", name, why, l.in(name, "log"), l.tail(name)), l.stop(name))
}

func (l *local) hash(name string, args []string) (string, error) {
	h := sha256.New()
	for _, file := range []string{name, name + ".toml"} {
		data, err := os.ReadFile(l.in(name, file))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%d\n", len(data))
		h.Write(data)
	}
	fmt.Fprintf(h, "%q", args)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// tail returns the last lines of a service's log.
func (l *local) tail(name string) string {
	data, _ := os.ReadFile(l.in(name, "log"))
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return "    " + strings.Join(lines[max(0, len(lines)-10):], "\n    ")
}

// running returns the process of a service, or nil. Its ID may belong to
// another program by now, so the command has to be the service's too.
func (l *local) running(name string) *process {
	data, err := os.ReadFile(l.in(name, "process.json"))
	if err != nil {
		return nil
	}
	p := &process{}
	if json.Unmarshal(data, p) != nil || p.PID <= 0 {
		return nil
	}
	text, err := exec.Command("ps", "-ww", "-o", "command=", "-p", strconv.Itoa(p.PID)).Output()
	if err != nil || !strings.HasPrefix(string(text), l.in(name, name)+" ") {
		return nil
	}
	return p
}

// stop ends a service, by force if it takes too long.
func (l *local) stop(name string) error {
	p := l.running(name)
	if p == nil {
		return nil
	}
	if err := syscall.Kill(p.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("%s: %w", name, err)
	}
	for end := time.Now().Add(stopTimeout); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if l.running(name) == nil {
			return nil
		}
	}
	fmt.Fprintf(l.out, "%s did not stop within %s and was killed\n", name, stopTimeout)
	if err := syscall.Kill(p.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// down stops services. The containers go on, and keep the data.
func (l *local) down(names []string) error {
	names, err := l.pick(names)
	if err != nil {
		return err
	}
	unlock, err := l.lock()
	if err != nil {
		return err
	}
	defer unlock()
	stopped := make([]error, len(names))
	each(len(names)+1, names, func(i int, name string) { stopped[i] = l.stop(name) })
	if err := errors.Join(stopped...); err != nil {
		return err
	}
	return l.ps()
}

// ps lists the services and where they are reached.
func (l *local) ps() error {
	names, err := l.pick(nil)
	if err != nil {
		return err
	}
	for _, s := range localServices {
		if !slices.Contains(names, s.name) {
			continue
		}
		state := "stopped"
		if p := l.running(s.name); p != nil {
			state = "pid " + strconv.Itoa(p.PID)
		}
		fmt.Fprintf(l.out, "  %-8s %-11s %s\n", s.name, state, s.address)
	}
	fmt.Fprintf(l.out, "Configurations and logs are in %s/<service>.\n", l.dir)
	return nil
}
