package main

import (
	"compress/gzip"
	"context"
	"debug/buildinfo"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The scripts run on the host as root. They find their input in variables
// that remote sets before them.
var (
	//go:embed scripts/probe.sh
	probeScript string
	//go:embed scripts/upload.sh
	uploadScript string
	//go:embed scripts/activate.sh
	activateScript string
)

// startTimeout is how many seconds a service has to start and be ready.
var startTimeout = 60

// A service's name becomes a directory, a systemd unit and a user.
var serviceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// plainArg is an argument that means the same to systemd as to a shell.
var plainArg = regexp.MustCompile(`^[A-Za-z0-9_./:=-]+$`)

// deployment is one version of a service on its way to a host.
type deployment struct {
	repo    *repo // with the version's commit as its head
	version string
	host    string
	ready   string   // URL that answers on the host once the service is ready
	args    []string // command line of the service, for a new unit
}

// deploy runs a released version of a service on a host under systemd. A
// version that does not stay up is replaced by the one that ran before.
func deploy(ctx context.Context, root, name, version, host, ready string, yes bool, out io.Writer) error {
	d, err := newDeployment(ctx, root, name, version, host, ready)
	if err != nil {
		return err
	}
	text, err := d.remote(ctx, probeScript, nil)
	if err != nil {
		return err
	}
	state := parseState(text)
	arch, err := d.check(state)
	if err != nil {
		return err
	}
	if state["current"] == version && state["active"] == "active" {
		fmt.Fprintf(out, "%s already runs %s %s.\n", host, name, version)
		return nil
	}

	fmt.Fprintf(out, "Deploy %s %s to %s\n", name, version, host)
	fmt.Fprintf(out, "  now       %s\n", orElse(state["current"], "not deployed"))
	if state["uploaded"] == "yes" {
		fmt.Fprintln(out, "  binary    already on the host")
	} else {
		fmt.Fprintf(out, "  binary    built from the tag for linux/%s\n", arch)
	}
	if state["unit"] == "not-found" {
		fmt.Fprintf(out, "  systemd   new unit and user %s, running %s %s\n", name, name, strings.Join(d.args, " "))
	} else {
		fmt.Fprintf(out, "  systemd   restart %s\n", name)
	}
	fmt.Fprintf(out, "  success   the process stays up for 10 seconds%s\n", map[bool]string{true: " and " + ready + " answers"}[ready != ""])
	if !yes {
		fmt.Fprintln(out, "Nothing was changed. Add -yes to carry this out.")
		return nil
	}

	if state["uploaded"] != "yes" {
		if err := d.upload(ctx, arch, out); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "Starting %s %s\n", name, version)
	text, err = d.remote(ctx, activateScript, nil)
	if ctx.Err() != nil {
		return fmt.Errorf("%w; %s finishes or undoes the change by itself, run the command again to see which", err, host)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(out, text)
	return nil
}

func orElse(text, other string) string {
	if text == "" {
		return other
	}
	return text
}

func newDeployment(ctx context.Context, root, name, version, host, ready string) (*deployment, error) {
	if !serviceName.MatchString(name) {
		return nil, fmt.Errorf("%w: %q is not the name of a service", errUsage, name)
	}
	if host == "" || strings.HasPrefix(host, "-") {
		return nil, fmt.Errorf("%w: %q is not a host", errUsage, host)
	}
	dir := filepath.Join(root, name)
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return nil, fmt.Errorf("%w: no repository %s in the workspace", errUsage, name)
	}
	r, err := readRepo(ctx, dir, true)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(r.modules, func(m *module) bool { return m.dir == "." })
	if i < 0 {
		return nil, fmt.Errorf("%s has no Go module at its root on origin/main", name)
	}
	if err := checkRelease(version); err != nil {
		return nil, err
	}
	commit, err := output(ctx, dir, "git", "rev-parse", "--verify", "--quiet", "refs/tags/"+version+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("%s %s is not released; the latest version is %s", name, version, orElse(r.modules[i].latest, "none"))
	}
	if err := checkTagPushed(ctx, r.modules[i], version); err != nil {
		return nil, err
	}
	r.head = commit
	files, err := output(ctx, dir, "git", "ls-tree", "--name-only", commit, "cmd/"+name+"/", "Dockerfile")
	if err != nil {
		return nil, err
	}
	if !strings.Contains(files, "cmd/"+name+"/") {
		return nil, fmt.Errorf("%s %s has no command cmd/%s to run", name, version, name)
	}
	d := &deployment{repo: r, version: version, host: host, ready: ready}
	dockerfile := ""
	if slices.Contains(strings.Fields(files), "Dockerfile") {
		if dockerfile, err = output(ctx, dir, "git", "show", commit+":Dockerfile"); err != nil {
			return nil, err
		}
	}
	d.args, err = serviceArgs(name, dockerfile)
	return d, err
}

// serviceArgs returns the arguments that the image of a service, the last
// stage of its Dockerfile, runs it with: some need a subcommand.
func serviceArgs(name, dockerfile string) ([]string, error) {
	args := []string{"-config", "/etc/" + name + "/" + name + ".toml"}
	for line := range strings.Lines(dockerfile) {
		if list, ok := strings.CutPrefix(line, "CMD "); ok {
			args = nil
			if err := json.Unmarshal([]byte(list), &args); err != nil {
				return nil, fmt.Errorf("%s: Dockerfile: %q is not a list of arguments", name, strings.TrimSpace(line))
			}
		}
	}
	for _, arg := range args {
		if !plainArg.MatchString(arg) {
			return nil, fmt.Errorf("%s: Dockerfile: tug cannot pass the argument %q to systemd", name, arg)
		}
	}
	return args, nil
}

// config is the file that the arguments name, if any.
func (d *deployment) config() string {
	if i := slices.Index(d.args, "-config"); i >= 0 && i+1 < len(d.args) {
		return d.args[i+1]
	}
	return ""
}

// parseState reads the key=value lines of the probe.
func parseState(text string) map[string]string {
	state := map[string]string{}
	for line := range strings.Lines(text) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			state[key] = value
		}
	}
	return state
}

// check returns the architecture of a host that can take the deployment.
func (d *deployment) check(state map[string]string) (string, error) {
	name := d.repo.name
	arch := map[string]string{"x86_64": "amd64", "aarch64": "arm64"}[state["machine"]]
	switch {
	case state["missing"] != "":
		return "", fmt.Errorf("%s lacks %s", d.host, state["missing"])
	case arch == "":
		return "", fmt.Errorf("%s is a %s machine; tug deploys to x86_64 and aarch64", d.host, state["machine"])
	case state["unit"] == "not-found" && state["config"] != "yes":
		return "", fmt.Errorf("%s has no %s; put the configuration of %s there first", d.host, d.config(), name)
	case state["unit"] != "not-found" && state["managed"] != "yes":
		return "", fmt.Errorf("%s has a unit %s that does not run /opt/%s/current/%s, so tug leaves it alone", d.host, name, name, name)
	}
	return arch, nil
}

func (d *deployment) upload(ctx context.Context, arch string, out io.Writer) error {
	tmp, err := os.MkdirTemp("", "tug-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	fmt.Fprintf(out, "Building %s %s\n", d.repo.name, d.version)
	binary, err := d.build(ctx, tmp, arch)
	if err != nil {
		return err
	}
	file, err := os.Open(binary)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Uploading %d MB, compressed\n", info.Size()>>20)
	// gzip checks what arrives, so a transfer that breaks off fails.
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		zw, _ := gzip.NewWriterLevel(pw, gzip.BestSpeed) // a valid level
		_, err := io.Copy(zw, file)
		pw.CloseWithError(errors.Join(err, zw.Close()))
	}()
	_, err = d.remote(ctx, uploadScript, pr)
	return err
}

// build compiles the service from a clean checkout of the tag, against the
// versions in its go.mod.
func (d *deployment) build(ctx context.Context, tmp, arch string) (string, error) {
	name := d.repo.name
	src := filepath.Join(tmp, "src")
	if err := checkout(ctx, d.repo, src); err != nil {
		return "", err
	}
	// Go stamps the version of the tag it finds on the commit.
	if _, err := output(ctx, src, "git", "tag", d.version); err != nil {
		return "", err
	}
	binary := filepath.Join(tmp, name)
	cmd := command(ctx, src, "go", "build", "-trimpath", "-buildvcs=true", "-o", binary, "./cmd/"+name)
	cmd.Env = append(cmd.Env, "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if text, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build: %w\n%s", err, text)
	}
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		return "", err
	}
	if info.Main.Version != d.version {
		return "", fmt.Errorf("the binary calls itself %s, not %s", info.Main.Version, d.version)
	}
	return binary, nil
}

// remote runs a script on the host, as root, and returns what it printed.
func (d *deployment) remote(ctx context.Context, script string, stdin io.Reader) (string, error) {
	var vars strings.Builder
	for _, v := range [][2]string{
		{"name", d.repo.name},
		{"version", d.version},
		{"args", strings.Join(d.args, " ")},
		{"config", d.config()},
		{"ready", d.ready},
		{"timeout", strconv.Itoa(startTimeout)},
	} {
		vars.WriteString(v[0] + "=" + quote(v[1]) + "\n")
	}
	run := "sh -c " + quote(vars.String()+script)
	// The login shell need not be a POSIX one, so it only starts sh.
	asRoot := "sh -c " + quote(`if [ "$(id -u)" = 0 ]; then exec `+run+`; else exec sudo -n `+run+`; fi`)
	cmd := command(ctx, "", "ssh", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "--", d.host, asRoot)
	var stdout, stderr strings.Builder
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %w\n%s", d.host, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func quote(text string) string { return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'" }
