package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"
)

const (
	readyTimeout = 90 * time.Second // as systemd has it
	stopTimeout  = 40 * time.Second // the services give themselves 30
)

// local is the services of a project on this machine.
type local struct {
	*project
	dir    string            // .tug in the project
	values map[string]string // secrets, and what setup scripts told
	out    io.Writer
}

// process is what tug keeps of a service it started.
type process struct {
	PID  int    `json:"pid"`
	Hash string `json:"hash"` // of its binary, arguments and configuration
}

// localProject locates the process records without opening the secret store.
func localProject(p *project, out io.Writer) (*local, error) {
	if len(p.Services) == 0 {
		return nil, fmt.Errorf("%s lists no services; see \"Run a project on your machine\" in tug's README", filepath.Join(p.root, projectFile))
	}
	return &local{project: p, dir: filepath.Join(p.root, ".tug"), values: map[string]string{}, out: out}, nil
}

func newLocal(p *project, out io.Writer) (*local, error) {
	l, err := localProject(p, out)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(l.dir, "secrets.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &l.values); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(l.dir, "secrets.json"), err)
	}
	return l, nil
}

func (l *local) in(name string, file ...string) string {
	return filepath.Join(append([]string{l.dir, name}, file...)...)
}

// pick checks the names of services, and returns all without any.
func (l *local) pick(names []string) ([]string, error) {
	for _, name := range names {
		if l.Services[name] == nil {
			return nil, fmt.Errorf("%w: %s has no service %q", errUsage, projectFile, name)
		}
	}
	if len(names) == 0 {
		return l.names(), nil
	}
	return names, nil
}

// up builds services from the working copy and runs them on this machine,
// with those they come after. Those that run already are replaced if their
// code or configuration changed.
func (l *local) up(ctx context.Context, names []string) error {
	names, err := l.pick(names)
	if err != nil {
		return err
	}
	waves, err := l.waves(names)
	if err != nil {
		return err
	}
	unlock, err := l.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if l.Compose != "" {
		fmt.Fprintf(l.out, "Starting the containers of %s\n", l.Compose)
		if _, err := output(ctx, l.root, "docker", "compose", "--file", l.Compose, "up", "--detach", "--wait", "--quiet-pull"); err != nil {
			return err
		}
	}

	all := slices.Concat(waves...)
	names = nil
	for _, s := range all {
		names = append(names, s.name)
	}
	fmt.Fprintf(l.out, "Building %s\n", strings.Join(names, ", "))
	built := make([]error, len(all))
	each(4, all, func(i int, s *service) { built[i] = l.build(ctx, s) })
	if err := errors.Join(built...); err != nil {
		return err
	}
	for _, wave := range waves {
		if err = l.startAll(ctx, wave); err != nil {
			break // the next ones need these
		}
	}
	return errors.Join(l.ps(), err)
}

func (l *local) startAll(ctx context.Context, wave []*service) error {
	// The configurations share secrets, so they are written one at a time.
	for _, s := range wave {
		if err := l.configure(s); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	started := make([]error, len(wave))
	each(len(wave), wave, func(i int, s *service) {
		if err := l.start(ctx, s); err != nil {
			started[i] = fmt.Errorf("%s: %w", s.name, err)
		}
	})
	if err := errors.Join(started...); err != nil {
		return err
	}
	for _, s := range wave {
		if err := l.setup(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	return nil
}

// setup runs the script of a service that is ready. The script has every
// value in a variable, such as TUG_ADMIN_TOKEN for admin_token, and prints
// new ones as name=value for the configurations of the services after it.
func (l *local) setup(ctx context.Context, s *service) error {
	if s.Setup == "" {
		return nil
	}
	cmd := command(ctx, l.root, "sh", s.Setup)
	for name, value := range l.values {
		cmd.Env = append(cmd.Env, "TUG_"+strings.ToUpper(name)+"="+value)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w\n%s", s.Setup, err, strings.TrimSpace(stderr.String()))
	}
	for line := range strings.Lines(stdout.String()) {
		name, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || !valueName.MatchString(name) {
			return fmt.Errorf("%s printed a line that is not name=value", s.Setup)
		}
		if err := l.keep(name, value); err != nil {
			return err
		}
	}
	return nil
}

var valueName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// lock keeps two commands from changing the same services at once.
func (l *local) lock() (unlock func() error, err error) {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return nil, err
	}
	// It has secrets, and the project may be a repository.
	if err := os.WriteFile(filepath.Join(l.dir, ".gitignore"), []byte("*\n"), 0o600); err != nil {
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

// build compiles the working copy of a service, against the modules that the
// project's go.work lists, if it has one.
func (l *local) build(ctx context.Context, s *service) error {
	if err := os.MkdirAll(l.in(s.name), 0o700); err != nil {
		return err
	}
	binary := l.in(s.name, s.name)
	cmd := command(ctx, filepath.Join(l.root, s.Package), "go", "build", "-trimpath", "-buildvcs=false", "-o", binary+".new", ".")
	cmd.Env = append(cmd.Env, "GOWORK="+goWork(l.root), "CGO_ENABLED=0")
	if text, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: go build: %w\n%s", s.name, err, text)
	}
	return os.Rename(binary+".new", binary)
}

// config is where the configuration of a service is.
func (l *local) config(s *service) string {
	if s.Config != "" {
		return filepath.Join(l.root, s.Config)
	}
	return l.in(s.name, s.name+".toml")
}

// configure writes the configuration of a service from its template, unless
// it is there: then it may have been edited.
func (l *local) configure(s *service) error {
	file := l.config(s)
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) || s.Template == "" {
		return err
	}
	t, err := template.New(filepath.Base(s.Template)).Funcs(template.FuncMap{
		"secret": l.secret,
		"ecKey":  l.ecKey,
		"value":  l.value,
		"dir":    func() string { return l.in(s.name) },
	}).ParseFiles(filepath.Join(l.root, s.Template))
	if err != nil {
		return err
	}
	var text bytes.Buffer
	if err := t.Execute(&text, nil); err != nil {
		return err
	}
	return os.WriteFile(file, text.Bytes(), 0o600)
}

// value returns what a setup script told.
func (l *local) value(name string) (string, error) {
	if l.values[name] == "" {
		return "", fmt.Errorf("no setup script printed %s=", name)
	}
	return l.values[name], nil
}

// secret returns the 32 random bytes, in base64, that go by a name.
func (l *local) secret(name string) (string, error) {
	if l.values[name] == "" {
		key := make([]byte, 32)
		rand.Read(key)
		if err := l.keep(name, base64.StdEncoding.EncodeToString(key)); err != nil {
			return "", err
		}
	}
	return l.values[name], nil
}

// ecKey returns the P-256 key, in PEM, that goes by a name.
func (l *local) ecKey(name string) (string, error) {
	if l.values[name] == "" {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return "", err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return "", err
		}
		if err := l.keep(name, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))); err != nil {
			return "", err
		}
	}
	return l.values[name], nil
}

func (l *local) keep(name, value string) error {
	l.values[name] = value
	data, err := json.MarshalIndent(l.values, "", "  ")
	if err != nil {
		return err
	}
	file := filepath.Join(l.dir, "secrets.json")
	if err := os.WriteFile(file+".new", append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// start runs a service that was built, and returns once it says that it is
// ready. One that runs already as it would be started now is left alone.
func (l *local) start(ctx context.Context, s *service) error {
	name := s.name
	dockerfile := ""
	if s.Args == nil {
		dir, _, err := l.repo(ctx, s)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(filepath.Join(dir, "Dockerfile"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		dockerfile = string(data)
	}
	args, err := s.command(dockerfile, l.config(s))
	if err != nil {
		return err
	}
	if i := slices.Index(args, "-config"); i >= 0 && i+1 < len(args) {
		args[i+1] = l.config(s) // an image names its own
	}
	hash, err := l.hash(s, args)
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
	return errors.Join(fmt.Errorf("it %s; the end of %s:\n%s", why, l.in(name, "log"), l.tail(name)), l.stop(name))
}

func (l *local) hash(s *service, args []string) (string, error) {
	h := sha256.New()
	for _, file := range []string{l.in(s.name, s.name), l.config(s)} {
		data, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) && !slices.Contains(args, file) {
			continue // a service without a configuration
		}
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
	width := 0
	for name := range l.Services {
		width = max(width, len(name))
	}
	for _, name := range l.names() {
		state := "stopped"
		if p := l.running(name); p != nil {
			state = "pid " + strconv.Itoa(p.PID)
		}
		fmt.Fprintln(l.out, strings.TrimRight(fmt.Sprintf("  %-*s  %-11s %s", width, name, state, l.Services[name].Address), " "))
	}
	fmt.Fprintf(l.out, "Logs, and the configurations that tug wrote, are in %s/<service>.\n", l.dir)
	return nil
}

// snapshot exports an allowlist of service fields. In particular a configured
// address may carry credentials, a private path or a signed query.
func (l *local) snapshot() error {
	type entry struct {
		Name    string   `json:"name"`
		PID     int      `json:"pid"`
		Address string   `json:"address,omitempty"`
		After   []string `json:"after,omitempty"`
	}
	services := make([]entry, 0, len(l.Services))
	for _, name := range l.names() {
		s := l.Services[name]
		item := entry{Name: name, Address: origin(s.Address), After: s.After}
		if p := l.running(name); p != nil {
			item.PID = p.PID
		}
		services = append(services, item)
	}
	return json.NewEncoder(l.out).Encode(struct {
		ObservedAt time.Time `json:"observedAt"`
		Services   []entry   `json:"services"`
	}{ObservedAt: time.Now().UTC(), Services: services})
}

func origin(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	switch u.Scheme {
	case "http", "https", "ws", "wss":
		return u.Scheme + "://" + u.Host
	}
	return ""
}
