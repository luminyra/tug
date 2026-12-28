package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"text/tabwriter"
)

const (
	defaultDevHost = "dev"
	defaultDevDir  = "/workspace/wt"
	devOriginFile  = ".tug-dev-origin"
)

var (
	devLockName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	devSlugChar = regexp.MustCompile(`[^a-z0-9]+`)
)

// defaultDevExcludes omits VCS metadata, local caches and platform-specific
// build outputs so syncing never overwrites remote Linux build caches or
// sends macOS binaries to a Linux build host.
var defaultDevExcludes = []string{
	"/.git/",
	"/.jj/",
	"/.tug/",
	"/" + devOriginFile,
	"/.remote-out/",
	"/.claude/",
	"/.github/",
	"/console-*/",
	"/console-*.zip",
	"/deck-design-review/",
	"/luminyra-images/",
	"/apps/apple/",
	"/apps/core/apple-export/check/",
	"/apps/core/apple-export/AhaCore/.build/",
	"/apps/core/apple-export/AhaCore/AhaCore.xcframework/",
	"/apps/react/desktop/out/",
	"/apps/react/desktop/release/",
	"/services/bin/",
	"/services/.cache/",
	"/services/.local/",
	"/services/.local-*/",
	"/site/out/",
	"/site/.next/",
	"/site/.generated/",
	"/parley/clients/apple/",
	"/sail/e2e/.local*/",
	"/sail/e2e/.state/",
	"/*/bin/",
	"/*/.local/",
	"/*/.local-*/",
	"node_modules/",
	"build/",
	".build/",
	".dart_tool/",
	".gradle/",
	".kotlin/",
	"DerivedData/",
	"xcuserdata/",
	"dist/",
	"demo-dist/",
	"coverage/",
	"playwright-report/",
	"test-results/",
	"src/test/shots/",
	"*.tsbuildinfo",
	"local.properties",
	".DS_Store",
	".idea/",
	"*.iml",
	".vscode/",
}

const devUsage = `tug dev syncs this worktree to an isolated directory on a remote build host.

  tug dev sync [-host h] [-dir d] [-only subdir]
        Incrementally sync the project (or one subdir plus go.work) to the host.

  tug dev run [-host h] [-dir d] [-only subdir] [-no-sync] [-lock auto|none|name] [-pull src[:dst]]... [--] <cmd...>
        Sync and run a command in the matching subdirectory on the host, with an
        isolated COMPOSE_PROJECT_NAME and automatic Gradle concurrency throttling.

  tug dev pull [-host h] [-dir d] <remote-path> [local-path]
        Pull a built artifact from this worktree's remote directory.
        Prefix with // to address from the project root rather than the current subdir.

  tug dev sh [-host h] [-dir d]
        Open an interactive shell in this worktree's remote directory.

  tug dev ls [-host h] [-dir d]
        List remote worktree directories and whether their local copy still exists.

  tug dev gc [-host h] [-dir d] [-all] [-yes]
        Remove stale remote worktree directories whose local copy is gone (or all
        with -all). Prints the plan; -yes carries it out.

Defaults: host from -host, TUG_DEV_HOST, tug.toml [dev].host, or "dev";
remote base dir from -dir, TUG_DEV_DIR, tug.toml [dev].dir, or "/workspace/wt".
`

type devTarget struct {
	root      string   // local project root (real path)
	cwdRel    string   // current working directory relative to root ("." or slash path)
	host      string   // ssh host alias
	baseDir   string   // remote base directory for isolated worktrees
	slug      string   // deterministic worktree directory name
	remoteDir string   // baseDir/slug
	excludes  []string // rsync exclude patterns
}

type devEntry struct {
	name   string
	size   string
	origin string
	status string // "active", "stale", or "unknown"
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func runDev(ctx context.Context, args []string, out io.Writer) error {
	// Support -C before the subcommand as well as after it.
	var preDir string
	for len(args) >= 2 && args[0] == "-C" {
		preDir = args[1]
		args = args[2:]
	}
	if len(args) == 0 || args[0] == "help" {
		_, err := io.WriteString(out, devUsage)
		return err
	}
	sub := args[0]
	flags := flag.NewFlagSet("dev "+sub, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("C", preDir, "")
	host := flags.String("host", "", "")
	baseDir := flags.String("dir", "", "")

	switch sub {
	case "sync":
		only := flags.String("only", "", "")
		rest, err := parse(flags, args[1:])
		if err != nil {
			return err
		}
		if len(rest) != 0 {
			return fmt.Errorf("%w: tug dev sync takes no positional arguments", errUsage)
		}
		t, err := openDevTarget(*dir, *host, *baseDir)
		if err != nil {
			return err
		}
		return t.sync(ctx, *only, out)

	case "run":
		only := flags.String("only", "", "")
		noSync := flags.Bool("no-sync", false, "")
		lockMode := flags.String("lock", "auto", "")
		var pulls stringList
		flags.Var(&pulls, "pull", "")
		// Stop flag parsing at the first non-flag argument so flags meant for
		// the remote command (e.g. `go test -count=1`) pass through untouched.
		if err := flags.Parse(args[1:]); err != nil {
			return fmt.Errorf("%w: %w", errUsage, err)
		}
		cmdArgs := flags.Args()
		if len(cmdArgs) == 0 {
			return fmt.Errorf("%w: tug dev run [flags] [--] <cmd...>", errUsage)
		}
		t, err := openDevTarget(*dir, *host, *baseDir)
		if err != nil {
			return err
		}
		return t.runCmd(ctx, *only, *noSync, *lockMode, pulls, cmdArgs, out)

	case "pull":
		rest, err := parse(flags, args[1:])
		if err != nil {
			return err
		}
		if len(rest) < 1 || len(rest) > 2 {
			return fmt.Errorf("%w: tug dev pull [flags] <remote-path> [local-path]", errUsage)
		}
		t, err := openDevTarget(*dir, *host, *baseDir)
		if err != nil {
			return err
		}
		dst := ""
		if len(rest) == 2 {
			dst = rest[1]
		}
		return t.pull(ctx, rest[0], dst, out)

	case "sh":
		rest, err := parse(flags, args[1:])
		if err != nil {
			return err
		}
		if len(rest) != 0 {
			return fmt.Errorf("%w: tug dev sh takes no positional arguments", errUsage)
		}
		t, err := openDevTarget(*dir, *host, *baseDir)
		if err != nil {
			return err
		}
		return t.shell(ctx, out)

	case "ls":
		rest, err := parse(flags, args[1:])
		if err != nil {
			return err
		}
		if len(rest) != 0 {
			return fmt.Errorf("%w: tug dev ls takes no positional arguments", errUsage)
		}
		t, err := openDevHost(*dir, *host, *baseDir)
		if err != nil {
			return err
		}
		return t.list(ctx, out)

	case "gc":
		all := flags.Bool("all", false, "")
		yes := flags.Bool("yes", false, "")
		rest, err := parse(flags, args[1:])
		if err != nil {
			return err
		}
		if len(rest) != 0 {
			return fmt.Errorf("%w: tug dev gc takes no positional arguments", errUsage)
		}
		t, err := openDevHost(*dir, *host, *baseDir)
		if err != nil {
			return err
		}
		return t.gc(ctx, *all, *yes, out)

	default:
		return fmt.Errorf("%w: unknown dev command %q", errUsage, sub)
	}
}

func openDevTarget(dir, hostFlag, baseDirFlag string) (*devTarget, error) {
	root, err := findRoot(dir)
	if err != nil {
		return nil, err
	}
	p, err := readProject(root)
	if err != nil {
		return nil, err
	}
	cwdRel := "."
	if dir == "" {
		if cwd, err := os.Getwd(); err == nil {
			if realCwd, err := filepath.EvalSymlinks(cwd); err == nil {
				if rel, err := filepath.Rel(root, realCwd); err == nil && filepath.IsLocal(rel) {
					cwdRel = filepath.ToSlash(rel)
				}
			}
		}
	}
	host, baseDir, extraExcludes, err := resolveDevConfig(p, hostFlag, baseDirFlag)
	if err != nil {
		return nil, err
	}
	slug := devSlug(root)
	excludes := make([]string, 0, len(defaultDevExcludes)+len(extraExcludes))
	excludes = append(excludes, defaultDevExcludes...)
	excludes = append(excludes, extraExcludes...)
	return &devTarget{
		root:      root,
		cwdRel:    cwdRel,
		host:      host,
		baseDir:   baseDir,
		slug:      slug,
		remoteDir: path.Join(baseDir, slug),
		excludes:  excludes,
	}, nil
}

// openDevHost resolves host/baseDir even when invoked outside a project (for ls/gc).
func openDevHost(dir, hostFlag, baseDirFlag string) (*devTarget, error) {
	var p *project
	if root, err := findRoot(dir); err == nil {
		p, _ = readProject(root)
	}
	host, baseDir, _, err := resolveDevConfig(p, hostFlag, baseDirFlag)
	if err != nil {
		return nil, err
	}
	return &devTarget{host: host, baseDir: baseDir}, nil
}

func resolveDevConfig(p *project, hostFlag, baseDirFlag string) (host, baseDir string, excludes []string, err error) {
	if p != nil && p.Dev != nil {
		host = p.Dev.Host
		baseDir = p.Dev.Dir
		excludes = p.Dev.Exclude
	}
	if v := os.Getenv("TUG_DEV_HOST"); v != "" {
		host = v
	}
	if v := os.Getenv("TUG_DEV_DIR"); v != "" {
		baseDir = v
	}
	if hostFlag != "" {
		host = hostFlag
	}
	if baseDirFlag != "" {
		baseDir = baseDirFlag
	}
	if host == "" {
		host = defaultDevHost
	}
	if baseDir == "" {
		baseDir = defaultDevDir
	}
	if strings.HasPrefix(host, "-") {
		return "", "", nil, fmt.Errorf("%w: %q is not a host", errUsage, host)
	}
	if !strings.HasPrefix(baseDir, "/") {
		return "", "", nil, fmt.Errorf("%w: -dir %q must be an absolute path", errUsage, baseDir)
	}
	return host, path.Clean(baseDir), excludes, nil
}

// devSlug produces a readable, shell-safe, collision-free directory name for a
// local worktree path: <sanitized-basename>-<sha256[:8]>.
func devSlug(realRoot string) string {
	base := strings.ToLower(filepath.Base(realRoot))
	base = strings.Trim(devSlugChar.ReplaceAllString(base, "-"), "-")
	if base == "" {
		base = "work"
	}
	if len(base) > 32 {
		base = strings.TrimRight(base[:32], "-")
	}
	sum := sha256.Sum256([]byte(realRoot))
	return base + "-" + hex.EncodeToString(sum[:4])
}

func (t *devTarget) remoteWorkdir() string {
	if t.cwdRel == "" || t.cwdRel == "." {
		return t.remoteDir
	}
	return path.Join(t.remoteDir, t.cwdRel)
}

func (t *devTarget) sync(ctx context.Context, only string, out io.Writer) error {
	only = filepath.ToSlash(filepath.Clean(only))
	if only == "." {
		only = ""
	}
	if only != "" {
		if !filepath.IsLocal(filepath.FromSlash(only)) {
			return fmt.Errorf("%w: -only %q must be a relative path inside the project", errUsage, only)
		}
		if info, err := os.Stat(filepath.Join(t.root, filepath.FromSlash(only))); err != nil || !info.IsDir() {
			return fmt.Errorf("-only %q is not a directory in %s", only, t.root)
		}
	}

	prep := fmt.Sprintf("mkdir -p %s && printf '%%s\\n' %s > %s",
		shellQuote(t.remoteDir),
		shellQuote(t.root),
		shellQuote(path.Join(t.remoteDir, devOriginFile)),
	)
	if only != "" {
		prep += fmt.Sprintf(" && mkdir -p %s", shellQuote(path.Join(t.remoteDir, only)))
	}
	if _, err := output(ctx, t.root, "ssh", t.host, prep); err != nil {
		return err
	}

	if only != "" {
		var workFiles []string
		for _, f := range []string{"go.work", "go.work.sum"} {
			if _, err := os.Stat(filepath.Join(t.root, f)); err == nil {
				workFiles = append(workFiles, f)
			}
		}
		if len(workFiles) > 0 {
			args := append([]string{"-az"}, workFiles...)
			args = append(args, fmt.Sprintf("%s:%s/", t.host, t.remoteDir))
			if err := stream(ctx, t.root, out, "rsync", args...); err != nil {
				return err
			}
		}
		args := t.rsyncArgs(only+"/", fmt.Sprintf("%s:%s/%s/", t.host, t.remoteDir, only))
		if err := stream(ctx, t.root, out, "rsync", args...); err != nil {
			return err
		}
		fmt.Fprintf(out, "synced %s -> %s:%s/%s\n", only, t.host, t.remoteDir, only)
		return nil
	}

	args := t.rsyncArgs("./", fmt.Sprintf("%s:%s/", t.host, t.remoteDir))
	if err := stream(ctx, t.root, out, "rsync", args...); err != nil {
		return err
	}
	fmt.Fprintf(out, "synced %s -> %s:%s\n", t.root, t.host, t.remoteDir)
	return nil
}

func (t *devTarget) rsyncArgs(src, dst string) []string {
	args := make([]string, 0, len(t.excludes)+4)
	args = append(args, "-az", "--delete")
	for _, ex := range t.excludes {
		args = append(args, "--exclude="+ex)
	}
	return append(args, src, dst)
}

func (t *devTarget) runCmd(ctx context.Context, only string, noSync bool, lockMode string, pulls []string, cmdArgs []string, out io.Writer) error {
	script, err := t.buildRunScript(lockMode, cmdArgs)
	if err != nil {
		return err
	}
	if !noSync {
		if err := t.sync(ctx, only, out); err != nil {
			return err
		}
	}
	if err := stream(ctx, t.root, out, "ssh", t.host, script); err != nil {
		return err
	}
	for _, spec := range pulls {
		src, dst, _ := strings.Cut(spec, ":")
		if err := t.pull(ctx, src, dst, out); err != nil {
			return err
		}
	}
	return nil
}

func (t *devTarget) buildRunScript(lockMode string, cmdArgs []string) (string, error) {
	execLine := formatRemoteCommand(cmdArgs)
	lockPrefix := ""
	switch lockMode {
	case "", "auto":
		if looksLikeGradle(cmdArgs) {
			lockPrefix = gradleSemaphoreSnippet()
		}
	case "none":
	default:
		if !devLockName.MatchString(lockMode) {
			return "", fmt.Errorf("%w: invalid -lock %q (use auto, none, or lowercase letters/digits/hyphens)", errUsage, lockMode)
		}
		lockPrefix = fmt.Sprintf("exec 9>/tmp/tug-dev-%s.lock && flock 9\n", lockMode)
	}

	var b strings.Builder
	b.WriteString("set -eu\n")
	fmt.Fprintf(&b, "export COMPOSE_PROJECT_NAME=%s\n", shellQuote("tug-"+t.slug))
	fmt.Fprintf(&b, "cd %s\n", shellQuote(t.remoteWorkdir()))
	b.WriteString(lockPrefix)
	b.WriteString(execLine)
	b.WriteByte('\n')
	return b.String(), nil
}

// gradleSemaphoreSnippet limits concurrent Gradle builds on the host to 2 slots
// using kernel-managed flock descriptors so parallel worktree agents queue
// cleanly instead of exhausting RAM.
func gradleSemaphoreSnippet() string {
	return `acquired=0
while [ "$acquired" -eq 0 ]; do
  for slot in 0 1; do
    exec 9>"/tmp/tug-dev-gradle-${slot}.lock"
    if flock -n 9; then
      acquired=1
      break
    fi
  done
  [ "$acquired" -eq 0 ] && sleep 1
done
`
}

func looksLikeGradle(cmdArgs []string) bool {
	joined := strings.ToLower(strings.Join(cmdArgs, " "))
	return strings.Contains(joined, "gradle")
}

func formatRemoteCommand(cmdArgs []string) string {
	if len(cmdArgs) == 1 {
		return cmdArgs[0]
	}
	quoted := make([]string, len(cmdArgs))
	for i, a := range cmdArgs {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}

func (t *devTarget) pull(ctx context.Context, src, dst string, out io.Writer) error {
	if src == "" {
		return fmt.Errorf("%w: pull source path is empty", errUsage)
	}
	var remotePath string
	switch {
	case strings.HasPrefix(src, "//"):
		rel := strings.TrimPrefix(src, "//")
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			return fmt.Errorf("%w: pull path %q must stay inside project", errUsage, src)
		}
		remotePath = path.Join(t.remoteDir, rel)
	case strings.HasPrefix(src, "/"):
		return fmt.Errorf("%w: pull path %q must be relative (or start with // for project root)", errUsage, src)
	default:
		if !filepath.IsLocal(filepath.FromSlash(src)) {
			return fmt.Errorf("%w: pull path %q must stay inside project", errUsage, src)
		}
		remotePath = path.Join(t.remoteWorkdir(), src)
	}

	if dst == "" {
		tugDir := filepath.Join(t.root, ".tug")
		if err := os.MkdirAll(tugDir, 0o755); err != nil {
			return err
		}
		ignore := filepath.Join(tugDir, ".gitignore")
		if _, err := os.Stat(ignore); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(ignore, []byte("*\n"), 0o644); err != nil {
				return err
			}
		}
		dst = filepath.Join(tugDir, "out", path.Base(remotePath))
	} else if !filepath.IsAbs(dst) {
		base := t.root
		if t.cwdRel != "" && t.cwdRel != "." {
			base = filepath.Join(t.root, filepath.FromSlash(t.cwdRel))
		}
		dst = filepath.Join(base, dst)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := stream(ctx, t.root, out, "rsync", "-az", fmt.Sprintf("%s:%s", t.host, remotePath), dst); err != nil {
		return err
	}
	fmt.Fprintf(out, "pulled %s\n", dst)
	return nil
}

func (t *devTarget) shell(ctx context.Context, out io.Writer) error {
	script := fmt.Sprintf("mkdir -p %s && cd %s && exec \"${SHELL:-/bin/bash}\" -l",
		shellQuote(t.remoteWorkdir()),
		shellQuote(t.remoteWorkdir()),
	)
	cmd := command(ctx, t.root, "ssh", "-t", t.host, script)
	if out == os.Stdout {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	} else {
		cmd.Stdout, cmd.Stderr = out, out
	}
	return cmd.Run()
}

func (t *devTarget) listEntries(ctx context.Context) ([]devEntry, error) {
	script := fmt.Sprintf(`set -eu
base=%s
[ -d "$base" ] || exit 0
for d in "$base"/*/; do
  [ -d "$d" ] || continue
  name=$(basename "$d")
  size=$(du -sh "$d" 2>/dev/null | awk '{print $1}')
  origin=""
  [ -f "$d/%s" ] && origin=$(cat "$d/%s")
  printf '%%s\t%%s\t%%s\n' "$name" "$size" "$origin"
done
`, shellQuote(t.baseDir), devOriginFile, devOriginFile)
	raw, err := output(ctx, ".", "ssh", t.host, script)
	if err != nil {
		return nil, err
	}
	if raw == "" {
		return nil, nil
	}
	var entries []devEntry
	for line := range strings.SplitSeq(raw, "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) < 2 {
			continue
		}
		e := devEntry{name: parts[0], size: parts[1]}
		if len(parts) == 3 {
			e.origin = strings.TrimSpace(parts[2])
		}
		switch {
		case e.origin == "":
			e.status = "unknown"
		default:
			if _, err := os.Stat(e.origin); err == nil {
				e.status = "active"
			} else if errors.Is(err, os.ErrNotExist) {
				e.status = "stale"
			} else {
				e.status = "unknown"
			}
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func (t *devTarget) list(ctx context.Context, out io.Writer) error {
	entries, err := t.listEntries(ctx)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		fmt.Fprintf(out, "No remote worktrees in %s:%s.\n", t.host, t.baseDir)
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "WORKTREE\tSIZE\tSTATUS\tLOCAL")
	for _, e := range entries {
		local := e.origin
		if local == "" {
			local = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", e.name, e.size, e.status, local)
	}
	return tw.Flush()
}

func (t *devTarget) gc(ctx context.Context, all, yes bool, out io.Writer) error {
	entries, err := t.listEntries(ctx)
	if err != nil {
		return err
	}
	var targets []devEntry
	for _, e := range entries {
		if all || e.status == "stale" {
			targets = append(targets, e)
		}
	}
	if len(targets) == 0 {
		fmt.Fprintf(out, "Nothing to clean in %s:%s.\n", t.host, t.baseDir)
		return nil
	}
	for _, e := range targets {
		fmt.Fprintf(out, "remove %s:%s (%s, %s)\n", t.host, path.Join(t.baseDir, e.name), e.size, e.status)
	}
	if !yes {
		fmt.Fprintln(out, "Nothing was changed. Add -yes to carry this out.")
		return nil
	}
	var rmPaths []string
	for _, e := range targets {
		if e.name == "" || strings.Contains(e.name, "/") || e.name == "." || e.name == ".." {
			return fmt.Errorf("refusing to remove unsafe entry %q", e.name)
		}
		rmPaths = append(rmPaths, shellQuote(path.Join(t.baseDir, e.name)))
	}
	if _, err := output(ctx, ".", "ssh", t.host, "rm -rf -- "+strings.Join(rmPaths, " ")); err != nil {
		return err
	}
	fmt.Fprintf(out, "Removed %d remote worktree(s).\n", len(targets))
	return nil
}

func stream(ctx context.Context, dir string, out io.Writer, name string, args ...string) error {
	cmd := command(ctx, dir, name, args...)
	cmd.Stdout = out
	if out == os.Stdout {
		cmd.Stderr = os.Stderr
	} else {
		cmd.Stderr = out
	}
	return cmd.Run()
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
