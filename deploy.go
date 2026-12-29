package main

import (
	"bytes"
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
	"time"

	"golang.org/x/mod/semver"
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

// A service's name becomes a directory, a systemd unit and a user.
var serviceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// plainArg is an argument that means the same to systemd as to a shell.
var plainArg = regexp.MustCompile(`^[A-Za-z0-9_./:=-]+$`)

// commitName is a commit's hash, alone or as the host names the version.
var commitName = regexp.MustCompile(`^([0-9]{14}-)?[0-9a-f]{7,40}$`)

// A pre-staged executable has no implied source revision or tag.
var artifactName = regexp.MustCompile(`^sha256-[a-f0-9]{64}$`)

// deployment is one version of a service on its way to a host.
type deployment struct {
	name    string
	repo    *repo // with the version's commit as its head
	module  *module
	pkg     string // of the service in the repository
	version string // a tag's, or what names a commit on the host
	tag     string // "" for a commit without one
	host    string
	args    []string // command line of the service
}

// deploy runs a version of services on a host under systemd, one after the
// other: a released one, or a commit of origin/main, by default its latest. A
// version that does not stay up is replaced by the one that ran before.
func deploy(ctx context.Context, p *project, names []string, version, host string, yes bool, out io.Writer) error {
	if host == "" || strings.HasPrefix(host, "-") {
		return fmt.Errorf("%w: %q is not a host", errUsage, host)
	}
	if semver.IsValid(host) {
		return fmt.Errorf("%w: %s is a version; name the host after it", errUsage, host)
	}
	// All are looked at before the first is changed.
	fetched := map[string]bool{}
	var all []*deployment
	for _, name := range names {
		d, err := newDeployment(ctx, p, name, version, host, fetched)
		if err != nil {
			return err
		}
		all = append(all, d)
	}
	changes := false
	var states []map[string]string
	for _, d := range all {
		state, err := d.plan(ctx, out)
		if err != nil {
			return err
		}
		states = append(states, state)
		changes = changes || state != nil
	}
	if !changes {
		return nil
	}
	if !yes {
		fmt.Fprintln(out, "Nothing was changed. Add -yes to carry this out.")
		return nil
	}
	for i, d := range all {
		if states[i] == nil {
			continue
		}
		if err := d.carryOut(ctx, states[i], out); err != nil {
			return err
		}
	}
	return nil
}

// plan prints what a deployment would do, and returns the state of the host,
// or nil if the version runs there already.
func (d *deployment) plan(ctx context.Context, out io.Writer) (map[string]string, error) {
	text, err := d.remote(ctx, probeScript, nil)
	if err != nil {
		return nil, err
	}
	state := parseState(text)
	arch, err := d.check(state)
	if err != nil {
		return nil, err
	}
	if state["current"] == d.version && state["active"] == "active" {
		fmt.Fprintf(out, "%s already runs %s %s.\n", d.host, d.name, d.version)
		return nil, nil
	}
	state["arch"] = arch
	fmt.Fprintf(out, "Deploy %s %s to %s\n", d.name, d.version, d.host)
	if d.repo != nil && d.tag == "" {
		subject, err := output(ctx, d.repo.dir, "git", "log", "-1", "--format=%s", d.repo.head)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(out, "  commit    %s\n", subject)
	}
	fmt.Fprintf(out, "  now       %s\n", orElse(state["current"], "not deployed"))
	switch {
	case state["uploaded"] == "yes":
		fmt.Fprintln(out, "  binary    already on the host")
	case d.tag == "":
		fmt.Fprintf(out, "  binary    built from the commit for linux/%s\n", arch)
	default:
		fmt.Fprintf(out, "  binary    built from the tag for linux/%s\n", arch)
	}
	fmt.Fprintf(out, "  systemd   %s.service runs %s %s\n", d.name, d.name, strings.Join(d.args, " "))
	return state, nil
}

func (d *deployment) carryOut(ctx context.Context, state map[string]string, out io.Writer) error {
	if state["uploaded"] != "yes" {
		if err := d.upload(ctx, state["arch"], out); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "Starting %s %s\n", d.name, d.version)
	text, err := d.remote(ctx, activateScript, nil)
	if ctx.Err() != nil {
		return fmt.Errorf("%w; %s finishes or undoes the change by itself, run the command again to see which", err, d.host)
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

func newDeployment(ctx context.Context, p *project, name, version, host string, fetched map[string]bool) (*deployment, error) {
	s, err := p.service(name)
	if err != nil {
		return nil, err
	}
	if artifactName.MatchString(version) {
		if s.Args == nil {
			return nil, fmt.Errorf("%s needs explicit args in tug.toml to activate a staged binary", name)
		}
		args, err := s.command("", hostConfig(name))
		return &deployment{name: name, version: version, host: host, args: args}, err
	}
	dir, pkg, err := p.repo(ctx, s)
	if err != nil {
		return nil, err
	}
	r, err := readRepo(ctx, dir, !fetched[dir])
	if err != nil {
		return nil, err
	}
	fetched[dir] = true
	if r.head == "" {
		return nil, fmt.Errorf("%s has no origin/main", dir)
	}
	d := &deployment{name: name, repo: r, pkg: pkg, host: host}
	if d.module = r.moduleOf(pkg); d.module == nil {
		return nil, fmt.Errorf("%s: no Go module around %s on origin/main", name, pkg)
	}
	if strings.HasPrefix(version, "v") && semver.IsValid(version) {
		err = d.atTag(ctx, version)
	} else {
		err = d.atCommit(ctx, version)
	}
	if err != nil {
		return nil, err
	}
	files, err := output(ctx, dir, "git", "ls-tree", "--name-only", r.head, pkg+"/", "Dockerfile")
	if err != nil {
		return nil, err
	}
	if !strings.Contains(files, pkg+"/") {
		return nil, fmt.Errorf("%s %s has no command %s to run", name, d.version, pkg)
	}
	dockerfile := ""
	if slices.Contains(strings.Fields(files), "Dockerfile") {
		if dockerfile, err = output(ctx, dir, "git", "show", r.head+":Dockerfile"); err != nil {
			return nil, err
		}
	}
	d.args, err = s.command(dockerfile, hostConfig(name))
	return d, err
}

// atTag deploys a released version: the tag of the service's module, or else
// that of the whole repository.
func (d *deployment) atTag(ctx context.Context, version string) error {
	if err := checkRelease(version); err != nil {
		return err
	}
	for _, tag := range slices.Compact([]string{d.module.tag(version), version}) {
		commit, err := output(ctx, d.repo.dir, "git", "rev-parse", "--verify", "--quiet", "refs/tags/"+tag+"^{commit}")
		if err != nil {
			continue
		}
		d.version, d.tag, d.repo.head = version, tag, commit
		return checkTagPushed(ctx, d.repo, tag)
	}
	return fmt.Errorf("%s %s is not released; the latest version is %s", d.name, version, orElse(d.module.latest, "none"))
}

// atCommit deploys a commit of origin/main, by default the latest. Others are
// refused: what runs on a host should be what everyone has.
func (d *deployment) atCommit(ctx context.Context, name string) error {
	if name != "" && name != "main" {
		if !commitName.MatchString(name) {
			return fmt.Errorf("%w: %q is neither a version such as v1.2.3, nor a commit, nor main", errUsage, name)
		}
		// The host knows a commit by its time as well.
		hash := name[strings.LastIndex(name, "-")+1:]
		commit, err := output(ctx, d.repo.dir, "git", "rev-parse", "--verify", "--quiet", hash+"^{commit}")
		if err != nil {
			return fmt.Errorf("%s has no commit %s", d.repo.dir, hash)
		}
		if _, err := output(ctx, d.repo.dir, "git", "merge-base", "--is-ancestor", commit, d.repo.head); err != nil {
			return fmt.Errorf("the commit %s is not on origin/main; push it there first", hash)
		}
		d.repo.head = commit
	}
	at, err := output(ctx, d.repo.dir, "git", "log", "-1", "--format=%ct", d.repo.head)
	if err != nil {
		return err
	}
	seconds, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return err
	}
	d.version = time.Unix(seconds, 0).UTC().Format("20060102150405") + "-" + d.repo.head[:12]
	return nil
}

// serviceArgs returns the arguments that the image of a service, the last
// stage of its Dockerfile, runs it with: some need a subcommand.
func serviceArgs(name, dockerfile string) ([]string, error) {
	args := []string{"-config", hostConfig(name)}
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
	if file := hostConfig(d.name); slices.Contains(d.args, file) {
		return file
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
	name := d.name
	arch := map[string]string{"x86_64": "amd64", "aarch64": "arm64"}[state["machine"]]
	switch {
	case state["missing"] != "":
		return "", fmt.Errorf("%s lacks %s", d.host, state["missing"])
	case arch == "":
		return "", fmt.Errorf("%s is a %s machine; tug deploys to x86_64 and aarch64", d.host, state["machine"])
	case state["config"] != "yes":
		return "", fmt.Errorf("%s has no %s; put the configuration of %s there first", d.host, d.config(), name)
	case state["unit"] != "not-found" && state["managed"] != "yes":
		return "", fmt.Errorf("%s has a unit %s that tug did not write, so tug leaves it alone", d.host, name)
	case artifactName.MatchString(d.version) && (state["uploaded"] != "yes" || state["digest"] != strings.TrimPrefix(d.version, "sha256-")):
		return "", fmt.Errorf("%s: missing or mismatched binary /opt/%s/%s/%s", d.host, name, d.version, name)
	}
	return arch, nil
}

func (d *deployment) upload(ctx context.Context, arch string, out io.Writer) error {
	tmp, err := os.MkdirTemp("", "tug-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	// go finds the modules of go.work by their real paths.
	if tmp, err = filepath.EvalSymlinks(tmp); err != nil {
		return err
	}
	fmt.Fprintf(out, "Building %s %s\n", d.name, d.version)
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

// build compiles the service from a clean checkout, against the versions in
// its go.mod, and the modules beside it if the repository has a go.work.
func (d *deployment) build(ctx context.Context, tmp, arch string) (string, error) {
	src := filepath.Join(tmp, "src")
	if err := checkout(ctx, d.repo, src); err != nil {
		return "", err
	}
	if d.tag != "" { // Go stamps the version of the tag it finds on the commit
		if _, err := output(ctx, src, "git", "tag", d.tag); err != nil {
			return "", err
		}
	}
	binary := filepath.Join(tmp, d.name)
	cmd := command(ctx, d.module.in(src), "go", "build", "-trimpath", "-buildvcs=true", "-o", binary, "./"+strings.TrimPrefix(d.pkg, d.module.dir+"/"))
	cmd.Env = append(cmd.Env, "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch, "GOWORK="+goWork(src))
	if text, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build: %w\n%s", err, text)
	}
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		return "", err
	}
	stamp := map[string]string{}
	for _, setting := range info.Settings {
		stamp[setting.Key] = setting.Value
	}
	if stamp["vcs.revision"] != d.repo.head || stamp["vcs.modified"] != "false" {
		return "", fmt.Errorf("the binary says it is of %s, modified: %s, not of %s", stamp["vcs.revision"], stamp["vcs.modified"], d.repo.head)
	}
	if d.tag == d.module.tag(d.version) && info.Main.Version != d.version {
		return "", fmt.Errorf("the binary calls itself %s, not %s", info.Main.Version, d.version)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		return "", err
	}
	if !bytes.Contains(data, []byte("NOTIFY_SOCKET")) {
		return "", fmt.Errorf("%s %s cannot tell systemd when it is ready; use a srv build with readiness notification support", d.name, d.version)
	}
	return binary, nil
}

// remote runs a script on the host, as root, and returns what it printed.
func (d *deployment) remote(ctx context.Context, script string, stdin io.Reader) (string, error) {
	var vars strings.Builder
	for _, v := range [][2]string{
		{"name", d.name},
		{"version", d.version},
		{"args", strings.Join(d.args, " ")},
		{"config", d.config()},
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
