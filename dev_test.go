package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeDevTools installs fake ssh and rsync executables into f's bin directory
// and records every invocation to log files for inspection.
func (f *fixture) fakeDevTools(lsOutput string) (sshLog, rsyncLog string) {
	f.Helper()
	bin := filepath.Join(f.root, "bin")
	sshLog = filepath.Join(f.root, "ssh.log")
	rsyncLog = filepath.Join(f.root, "rsync.log")
	lsFile := filepath.Join(f.root, "ls.out")
	f.write(lsFile, lsOutput)

	sshBin := filepath.Join(bin, "ssh")
	f.write(sshBin, `#!/bin/sh
printf '%s\n' "$*" >> "`+sshLog+`"
case "$*" in
*"du -sh"*) cat "`+lsFile+`" ;;
*"FAKE_FAIL"*) echo "boom" >&2; exit 1 ;;
*"echo ok"*) echo "remote-ok" ;;
esac
`)
	if err := os.Chmod(sshBin, 0o755); err != nil {
		f.Fatal(err)
	}

	rsyncBin := filepath.Join(bin, "rsync")
	f.write(rsyncBin, `#!/bin/sh
printf '%s\n' "$*" >> "`+rsyncLog+`"
last=""
for a in "$@"; do last="$a"; done
case "$last" in
*:*) ;;
*) mkdir -p "$(dirname "$last")"; printf 'artifact' > "$last" ;;
esac
`)
	if err := os.Chmod(rsyncBin, 0o755); err != nil {
		f.Fatal(err)
	}
	return sshLog, rsyncLog
}

func readLog(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDevSlug(t *testing.T) {
	a := devSlug("/tmp/wt1/aha")
	b := devSlug("/tmp/wt2/aha")
	if a == b {
		t.Fatalf("same basename in different dirs collided: %s", a)
	}
	if !strings.HasPrefix(a, "aha-") {
		t.Fatalf("unexpected slug prefix: %s", a)
	}
	if got := devSlug("/tmp/___"); !strings.HasPrefix(got, "work-") {
		t.Fatalf("expected fallback work- prefix, got %s", got)
	}
	long := devSlug("/tmp/" + strings.Repeat("a", 50))
	if len(long) > 32+1+8 {
		t.Fatalf("slug too long: %s", long)
	}
}

func TestDevSyncAndOnly(t *testing.T) {
	f := newFixture(t)
	f.write(filepath.Join(f.work, "go.work.sum"), "")
	f.write(filepath.Join(f.work, "tug.toml"), "[dev]\nhost = \"buildbox\"\ndir = \"/srv/wt\"\nexclude = [\"/extra/\"]\n")
	f.write(filepath.Join(f.work, "svc", "main.go"), "package main\n")
	sshLog, rsyncLog := f.fakeDevTools("")

	out, err := f.run("dev", "sync")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "synced", "buildbox:/srv/wt/")
	contains(t, readLog(t, sshLog), "buildbox", ".tug-dev-origin")
	contains(t, readLog(t, rsyncLog), "--exclude=/extra/", "--exclude=node_modules/", "buildbox:/srv/wt/")

	out, err = f.run("dev", "sync", "-only", "svc")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "synced svc -> buildbox:/srv/wt/")
	rlog := readLog(t, rsyncLog)
	contains(t, rlog, "go.work", "svc/")
}

func TestDevRunLockSubdirAndPull(t *testing.T) {
	f := newFixture(t)
	f.write(filepath.Join(f.work, "apps", "android", "build.gradle.kts"), "")
	sshLog, rsyncLog := f.fakeDevTools("")

	origWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWd) })
	sub := filepath.Join(f.work, "apps", "android")
	if err := os.Chdir(sub); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	err = run(context.Background(), []string{
		"dev", "run", "-host", "dev", "-pull", "app/app-debug.apk",
		"--", "gradle", ":app:assembleDebug", "--info",
	}, &buf)
	if err != nil {
		t.Fatalf("%v\n%s", err, buf.String())
	}
	slog := readLog(t, sshLog)
	contains(t, slog, "COMPOSE_PROJECT_NAME='tug-", "/apps/android'", "tug-dev-gradle-${slot}.lock", "'gradle' ':app:assembleDebug' '--info'")
	contains(t, buf.String(), "pulled ", filepath.Join(".tug", "out", "app-debug.apk"))
	if _, err := os.Stat(filepath.Join(f.work, ".tug", ".gitignore")); err != nil {
		t.Fatalf("expected .tug/.gitignore: %v", err)
	}

	// Custom lock + no-sync + single shell string + // project-root pull with custom dst.
	buf.Reset()
	err = run(context.Background(), []string{
		"dev", "run", "-no-sync", "-lock", "my-lock", "-pull", "//out/bin:custom/bin",
		"echo ok && true",
	}, &buf)
	if err != nil {
		t.Fatalf("%v\n%s", err, buf.String())
	}
	contains(t, buf.String(), "remote-ok", "pulled ")
	contains(t, readLog(t, sshLog), "flock 9", "tug-dev-my-lock.lock", "echo ok && true")
	contains(t, readLog(t, rsyncLog), "/out/bin")
	if _, err := os.Stat(filepath.Join(sub, "custom", "bin")); err != nil {
		t.Fatalf("expected custom pulled file: %v", err)
	}

	// -lock none
	buf.Reset()
	err = run(context.Background(), []string{"dev", "run", "-no-sync", "-lock", "none", "echo ok"}, &buf)
	if err != nil {
		t.Fatalf("%v\n%s", err, buf.String())
	}
}

func TestDevPullShellListAndGC(t *testing.T) {
	f := newFixture(t)
	activeDir := filepath.Join(f.root, "active-wt")
	if err := os.MkdirAll(activeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	staleDir := filepath.Join(f.root, "gone-wt")
	lsOut := "active-11111111\t42M\t" + activeDir + "\n" +
		"stale-22222222\t120M\t" + staleDir + "\n" +
		"orphan-33333333\t5M\t\n"
	sshLog, _ := f.fakeDevTools(lsOut)

	// Direct pull
	out, err := f.run("dev", "pull", "bin/app")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "pulled ")

	// Interactive shell
	out, err = f.run("dev", "sh")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, readLog(t, sshLog), "-t dev")

	// List
	out, err = f.run("dev", "ls")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "WORKTREE", "active-11111111", "active", "stale-22222222", "stale", "orphan-33333333", "unknown")

	// GC plan (dry run)
	out, err = f.run("dev", "gc")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "remove dev:/workspace/wt/stale-22222222", "Nothing was changed")
	if strings.Contains(out, "active-11111111") {
		t.Fatalf("gc plan should not include active worktree:\n%s", out)
	}

	// GC carry out
	out, err = f.run("dev", "gc", "-yes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "Removed 1 remote worktree(s)")
	contains(t, readLog(t, sshLog), "rm -rf -- '/workspace/wt/stale-22222222'")

	// GC -all -yes
	out, err = f.run("dev", "gc", "-all", "-yes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "Removed 3 remote worktree(s)")

	// Empty list / nothing to clean
	f.fakeDevTools("")
	out, err = f.run("dev", "ls")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "No remote worktrees")
	out, err = f.run("dev", "gc")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "Nothing to clean")
}

func TestDevUsageAndErrors(t *testing.T) {
	f := newFixture(t)
	f.fakeDevTools("")
	t.Chdir(f.work)

	// Help
	out, err := f.run("dev")
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "tug dev sync", "tug dev run", "tug dev gc")

	for _, args := range [][]string{
		{"dev", "bogus"},
		{"dev", "sync", "extra"},
		{"dev", "sync", "-only", "../outside"},
		{"dev", "run"},
		{"dev", "run", "-lock", "BAD_LOCK!", "echo ok"},
		{"dev", "run", "-host", "-bad", "echo ok"},
		{"dev", "run", "-dir", "relative/path", "echo ok"},
		{"dev", "pull"},
		{"dev", "pull", "/abs/path"},
		{"dev", "pull", "../escape"},
		{"dev", "pull", "//../escape"},
		{"dev", "sh", "extra"},
		{"dev", "ls", "extra"},
		{"dev", "gc", "extra"},
	} {
		if _, err := f.run(args...); !errors.Is(err, errUsage) {
			t.Errorf("tug %v: got %v, want errUsage", args, err)
		}
	}

	// Non-existent -only directory
	if _, err := f.run("dev", "sync", "-only", "missing"); err == nil {
		t.Error("expected error for missing -only dir")
	}

	// Invalid dev config in tug.toml
	f.write(filepath.Join(f.work, "tug.toml"), "[dev]\ndir = \"relative\"\n")
	if _, err := f.run("dev", "sync"); err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Errorf("expected absolute path error, got %v", err)
	}
	f.write(filepath.Join(f.work, "tug.toml"), "[dev]\nhost = \"-bad\"\n")
	if _, err := f.run("dev", "sync"); err == nil || !strings.Contains(err.Error(), "not a host") {
		t.Errorf("expected host error, got %v", err)
	}

	// Env override
	f.write(filepath.Join(f.work, "tug.toml"), "")
	t.Setenv("TUG_DEV_HOST", "envhost")
	t.Setenv("TUG_DEV_DIR", "/env/wt")
	out, err = f.run("dev", "sync")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "envhost:/env/wt/")
}
