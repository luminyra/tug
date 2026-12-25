package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	modpath "golang.org/x/mod/module"
	"golang.org/x/mod/zip"
)

// fixture is a workspace whose repositories push to bare repositories on
// disk and whose modules come from a module proxy on disk. Only gh is faked.
type fixture struct {
	*testing.T
	root, work, proxy string
}

func newFixture(t *testing.T) *fixture {
	root := t.TempDir()
	f := &fixture{t, root, filepath.Join(root, "work"), filepath.Join(root, "proxy")}
	bin := filepath.Join(root, "bin")
	f.write(filepath.Join(bin, "gh"), "#!/bin/sh\necho \"$FAKE_RUNS\"\n")
	if err := os.Chmod(filepath.Join(bin, "gh"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(f.work, "go.work"), "go 1.27\n")
	f.write(filepath.Join(root, "gitconfig"), "[user]\n\tname = Tester\n\temail = tester@example.test\n[init]\n\tdefaultBranch = main\n")
	for key, value := range map[string]string{
		"PATH":                bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"FAKE_RUNS":           `[{"status":"completed","conclusion":"success"}]`,
		"GIT_CONFIG_GLOBAL":   filepath.Join(root, "gitconfig"),
		"GIT_CONFIG_NOSYSTEM": "1",
		"GOPROXY":             "file://" + f.proxy,
		"GOSUMDB":             "off",
		"GOPRIVATE":           "",
		"GONOPROXY":           "",
		"GOMODCACHE":          filepath.Join(root, "mod"),
		"GOFLAGS":             "-modcacherw",
		"TMPDIR":              filepath.Join(root, "tmp"),
	} {
		t.Setenv(key, value)
	}
	if err := os.Mkdir(filepath.Join(root, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) write(file, text string) {
	f.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) git(dir string, args ...string) string {
	f.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	text, err := cmd.CombinedOutput()
	if err != nil {
		f.Fatalf("git %v: %v\n%s", args, err, text)
	}
	return strings.TrimSpace(string(text))
}

func (f *fixture) dir(repo string) string    { return filepath.Join(f.work, repo) }
func (f *fixture) remote(repo string) string { return filepath.Join(f.root, "remote", repo+".git") }

// commit writes files to a repository, made on first use, and pushes them.
func (f *fixture) commit(repo string, files map[string]string) {
	f.Helper()
	dir := f.dir(repo)
	if _, err := os.Stat(dir); err != nil {
		f.git(f.root, "init", "--quiet", "--bare", f.remote(repo))
		f.git(f.root, "init", "--quiet", dir)
		f.git(dir, "remote", "add", "origin", f.remote(repo))
	}
	for name, text := range files {
		f.write(filepath.Join(dir, name), text)
	}
	f.git(dir, "add", ".")
	f.git(dir, "commit", "--quiet", "-m", "change")
	f.git(dir, "push", "--quiet", "origin", "HEAD:main")
}

func (f *fixture) tag(repo, tag string) {
	f.Helper()
	f.git(f.dir(repo), "tag", tag)
	f.git(f.dir(repo), "push", "--quiet", "origin", tag)
}

// serve puts the module in a repository's working copy on the proxy.
func (f *fixture) serve(repo, version string) {
	f.Helper()
	mod, err := os.ReadFile(filepath.Join(f.dir(repo), "go.mod"))
	if err != nil {
		f.Fatal(err)
	}
	at := filepath.Join(f.proxy, "example.test/x", repo, "@v", version)
	f.write(at+".mod", string(mod))
	f.write(at+".info", `{"Version":"`+version+`"}`)
	var archive bytes.Buffer
	if err := zip.CreateFromDir(&archive, modpath.Version{Path: "example.test/x/" + repo, Version: version}, f.dir(repo)); err != nil {
		f.Fatal(err)
	}
	f.write(at+".zip", archive.String())
}

func (f *fixture) run(args ...string) (string, error) {
	var out bytes.Buffer
	err := run(f.Context(), append(args, "-C", f.work), &out)
	return out.String(), err
}

func (f *fixture) onMain(repo, file string) string {
	f.Helper()
	return f.git(f.remote(repo), "show", "main:"+file)
}

func contains(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
}

const (
	ci       = ".github/workflows/ci.yml"
	makefile = "check:\n\tgo mod tidy -diff\n\tgo vet ./...\n\ttouch left-behind\n"
)

func user(name string) map[string]string {
	return map[string]string{
		"go.mod":   "module example.test/x/" + name + "\n\ngo 1.27\n\nrequire example.test/x/lib v0.1.0\n",
		"a.go":     "package " + name + "\n\nimport \"example.test/x/lib\"\n\nvar N int = lib.N\n",
		"Makefile": makefile,
		ci:         "",
	}
}

// platform is lib at v0.1.0 with v0.2.0 prepared, and what depends on it:
// good and its integration module, bad, which v0.2.0 breaks, and busy, which
// has uncommitted work.
func platform(t *testing.T) *fixture {
	f := newFixture(t)
	f.commit("lib", map[string]string{
		"go.mod":   "module example.test/x/lib\n\ngo 1.27\n",
		"lib.go":   "package lib\n\nvar N, Old int\n",
		"Makefile": makefile,
		ci:         "",
	})
	f.tag("lib", "v0.1.0")
	f.serve("lib", "v0.1.0")
	sums := func(dir string) {
		cmd := exec.Command("go", "mod", "tidy")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), goEnv...)
		if text, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go mod tidy: %v\n%s", err, text)
		}
	}
	for _, name := range []string{"good", "bad", "busy"} {
		files := user(name)
		switch name {
		case "good":
			files["integration/go.mod"] = "module example.test/x/good/integration\n\ngo 1.27\n\nrequire example.test/x/good v0.0.0\n\nreplace example.test/x/good => ../\n"
			files["integration/a.go"] = "package integration\n\nimport \"example.test/x/good\"\n\nvar N = good.N\n"
			files["Makefile"] = makefile + "\tcd integration && go mod tidy -diff && go vet ./...\n"
		case "bad":
			files["a.go"] = strings.ReplaceAll(files["a.go"], "lib.N", "lib.Old")
		}
		for file, text := range files {
			f.write(filepath.Join(f.dir(name), file), text)
		}
		sums(f.dir(name))
		if name == "good" {
			sums(filepath.Join(f.dir(name), "integration"))
		}
		f.git(f.root, "init", "--quiet", "--bare", f.remote(name))
		f.git(f.dir(name), "init", "--quiet")
		f.git(f.dir(name), "remote", "add", "origin", f.remote(name))
		f.commit(name, nil)
	}
	f.write(filepath.Join(f.dir("busy"), "draft.go"), "package busy\n")
	f.commit("lib", map[string]string{
		"lib.go":       "package lib\n\nvar N int\n",
		"CHANGELOG.md": "## [0.2.0]\n\nReleased as `v0.2.0`.\n",
	})
	f.serve("lib", "v0.2.0")
	return f
}

func TestReleaseUpdatesDependents(t *testing.T) {
	f := platform(t)

	plan, err := f.run("release", "lib", "v0.2.0")
	if err != nil {
		t.Fatalf("%v\n%s", err, plan)
	}
	contains(t, plan, "ok    CI passed", "Update 2 repositories", "good (v0.1.0)", "Skip 1 repositories", "busy has uncommitted changes", "Nothing was changed")
	if tags := f.git(f.remote("lib"), "tag"); tags != "v0.1.0" {
		t.Fatalf("the plan changed the tags to %q", tags)
	}

	out, err := f.run("release", "lib", "v0.2.0", "-yes")
	if err == nil || !strings.Contains(err.Error(), "1 of 2 repositories failed to move to lib v0.2.0: bad") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	contains(t, out, "Released lib v0.2.0", "ok    good", "FAIL  bad", "undefined: lib.Old")
	if got, want := f.git(f.remote("lib"), "rev-parse", "v0.2.0^{commit}"), f.git(f.remote("lib"), "rev-parse", "main"); got != want {
		t.Errorf("v0.2.0 is at %s, main at %s", got, want)
	}
	contains(t, f.onMain("good", "go.mod"), "example.test/x/lib v0.2.0")
	contains(t, f.onMain("good", "integration/go.mod"), "example.test/x/lib v0.2.0")
	contains(t, f.onMain("bad", "go.mod"), "example.test/x/lib v0.1.0")
	contains(t, f.onMain("busy", "go.mod"), "example.test/x/lib v0.1.0")
	if files := f.git(f.remote("good"), "show", "--format=%s by %an", "--name-only", "main"); files != "Require lib v0.2.0 by Tester\n\ngo.mod\ngo.sum\nintegration/go.mod\nintegration/go.sum" {
		t.Errorf("the commit holds:\n%s", files)
	}
	contains(t, f.git(f.dir("busy"), "status", "--porcelain"), "draft.go")
	if left, _ := filepath.Glob(filepath.Join(f.root, "tmp", "tug-*", "update", "*")); len(left) != 2 {
		t.Errorf("only the checkout and the log of bad should be kept, found %v", left)
	}

	// Once bad is fixed, the same command finishes the rest.
	f.commit("bad", map[string]string{"a.go": user("bad")["a.go"]})
	out, err = f.run("release", "lib", "v0.2.0", "-yes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "already released", "Update 1 repositories", "ok    bad")
	contains(t, f.onMain("bad", "go.mod"), "example.test/x/lib v0.2.0")
}

// A repository that cannot be reached after it took a push was still pushed.
func TestReleaseSurvivesLossOfRemote(t *testing.T) {
	f := platform(t)
	for _, repo := range []string{"lib", "good"} {
		hook := filepath.Join(f.remote(repo), "hooks", "post-receive")
		f.write(hook, "#!/bin/sh\nmv HEAD HEAD.off\n")
		if err := os.Chmod(hook, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	out, err := f.run("release", "lib", "v0.2.0", "-yes")
	if err == nil || strings.Contains(err.Error(), "not released") || !strings.HasSuffix(err.Error(), ": bad") {
		t.Errorf("err = %v", err)
	}
	contains(t, out, "Released lib v0.2.0", "ok    good")
}

// The checks of good do not visit its module extra, which v0.2.0 breaks.
func TestReleaseChecksEveryModule(t *testing.T) {
	f := platform(t)
	f.commit("good", map[string]string{
		"extra/go.mod": "module example.test/x/good/extra\n\ngo 1.27\n\nrequire example.test/x/lib v0.1.0\n",
		"extra/a.go":   "package extra\n\nimport \"example.test/x/lib\"\n\nvar N = lib.Old\n",
	})
	out, err := f.run("release", "lib", "v0.2.0", "-yes")
	if err == nil || !strings.HasSuffix(err.Error(), ": bad, good") {
		t.Errorf("err = %v", err)
	}
	contains(t, out, "good/extra: go vet")
	contains(t, f.onMain("good", "go.mod"), "example.test/x/lib v0.1.0")
}

func TestReleaseRefusesLocalTag(t *testing.T) {
	f := platform(t)
	f.git(f.dir("lib"), "tag", "v0.2.0")
	if out, err := f.run("release", "lib", "v0.2.0", "-yes"); err == nil || !strings.Contains(err.Error(), "origin does not") {
		t.Errorf("err = %v\n%s", err, out)
	}
}

func TestInterrupt(t *testing.T) {
	f := platform(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := run(ctx, []string{"status", "-C", f.work}, io.Discard); !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "\n") {
		t.Errorf("err = %v, want it once", err)
	}
}

func TestReleaseRefuses(t *testing.T) {
	f := platform(t)
	refused := func(want string) {
		t.Helper()
		out, err := f.run("release", "lib", "v0.2.0", "-yes")
		if err == nil || !strings.Contains(err.Error(), "not ready") {
			t.Errorf("err = %v", err)
		}
		contains(t, out, want)
		if tags := f.git(f.remote("lib"), "tag"); tags != "v0.1.0" {
			t.Fatalf("tags are %q", tags)
		}
	}
	for runs, want := range map[string]string{
		`[]`:                         "no run of ci.yml",
		`[{"status":"in_progress"}]`: "is in_progress",
		`[{"status":"completed","conclusion":"failure"}]`: "ended in failure",
	} {
		t.Setenv("FAKE_RUNS", runs)
		refused(want)
	}
	t.Setenv("FAKE_RUNS", `[{"status":"completed","conclusion":"success"}]`)

	f.write(filepath.Join(f.dir("lib"), "draft.go"), "package lib\n")
	refused("uncommitted changes")
	f.git(f.dir("lib"), "add", ".")
	f.git(f.dir("lib"), "commit", "--quiet", "-m", "local")
	refused("1 commits are not on origin/main")
	// jj leaves HEAD detached, so a local main can be ahead of it.
	f.git(f.dir("lib"), "checkout", "--quiet", "--detach", "origin/main")
	refused("1 commits are not on origin/main")
	f.git(f.dir("lib"), "branch", "--quiet", "--force", "main", "origin/main")

	out, err := f.run("release", "lib", "v0.1.1")
	if err == nil {
		t.Error("released a version the changelog does not have")
	}
	contains(t, out, "no line \"Released as `v0.1.1`.\"")

	f.commit("lib", map[string]string{"lib.go": "package lib\n\nvar N undefined\n"})
	out, err = f.run("release", "lib", "v0.2.0", "-yes")
	if err == nil || !strings.Contains(err.Error(), "undefined: undefined") || !strings.Contains(err.Error(), "not released") {
		t.Errorf("err = %v\n%s", err, out)
	}
	if tags := f.git(f.remote("lib"), "tag"); tags != "v0.1.0" {
		t.Errorf("tags are %q", tags)
	}
}

func TestReleaseWaitsForProxy(t *testing.T) {
	f := platform(t)
	if err := os.RemoveAll(filepath.Join(f.proxy, "example.test/x/lib/@v/v0.2.0.info")); err != nil {
		t.Fatal(err)
	}
	timeout, interval := proxyTimeout, proxyInterval
	proxyTimeout, proxyInterval = 50*time.Millisecond, 10*time.Millisecond
	defer func() { proxyTimeout, proxyInterval = timeout, interval }()
	_, err := f.run("release", "lib", "v0.2.0", "-yes")
	if err == nil || !strings.Contains(err.Error(), "Run the same command again") {
		t.Errorf("err = %v", err)
	}
	contains(t, f.onMain("good", "go.mod"), "example.test/x/lib v0.1.0")
}

func TestStatus(t *testing.T) {
	f := platform(t)
	f.tag("lib", "v0.2.0")
	f.commit("lib", map[string]string{"lib.go": "package lib\n\nvar N, M int\n", "lib_test.go": "package lib\n", "examples/a.go": "package a\n"})
	f.commit("plain", map[string]string{"go.mod": "module example.test/x/plain\n\ngo 1.27\n\nrequire example.test/x/gone v1.0.0\n"})
	f.git(f.work, "init", "--quiet", "new")
	for _, args := range [][]string{{"status"}, {"status", "-offline"}} {
		out, err := f.run(args...)
		if err != nil {
			t.Fatal(err)
		}
		contains(t, out,
			"Behind: 3 of 3 requirements",
			"  lib  v0.2.0  3  bad (v0.1.0), busy (v0.1.0), good (v0.1.0)",
			"Unreleased: 1 modules",
			"  lib  v0.2.0  1 files  lib.go\n",
			"Without CI: plain\n",
			"not checked: gone\n",
			"without an origin/main: new\n")
	}
}

func TestUsage(t *testing.T) {
	f := platform(t)
	for _, args := range [][]string{
		{"deploy"},
		{"status", "lib"},
		{"status", "-nope"},
		{"release", "lib"},
		{"release", "lib", "v0.2.0", "-j", "0"},
		{"release", "nothing", "v0.2.0"},
		{"release", "lib", "0.2.0"},
		{"release", "lib", "v0.2.0-rc.1"},
		{"release", "lib", "v2.0.0"},
		{"release", "lib", "v0.0.9"},
		{"release", "lib", "v0.20.0"},
	} {
		if out, err := f.run(args...); !errors.Is(err, errUsage) {
			t.Errorf("tug %v: err = %v\n%s", args, err, out)
		}
	}
	for _, args := range [][]string{nil, {"help"}, {"-h"}, {"release", "-h"}, {"status", "--help"}} {
		var out bytes.Buffer
		if err := run(t.Context(), args, &out); err != nil || out.String() != usage {
			t.Errorf("tug %v: %v\n%s", args, err, &out)
		}
	}
	if err := run(t.Context(), []string{"status", "-C", t.TempDir()}, io.Discard); err == nil {
		t.Error("an empty directory passed for a workspace")
	}
}

func TestFindRoot(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(deep)
	if dir, err := findRoot(""); err == nil {
		t.Errorf("found %s without a go.work", dir)
	}
	if err := os.WriteFile(filepath.Join(root, "go.work"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if dir, err := findRoot(""); err != nil || dir != root {
		t.Errorf("findRoot = %s, %v; want %s", dir, err, root)
	}
}

func TestLatest(t *testing.T) {
	tags := []string{"v0.9.0", "v0.10.0", "v0.11.0-rc.1", "v1", "latest", "sdk/v0.12.0", "sdk/usage/v3.0.0"}
	for dir, want := range map[string]string{".": "v0.10.0", "sdk": "v0.12.0", "api": ""} {
		if got := latest(dir, tags); got != want {
			t.Errorf("latest(%s) = %q, want %q", dir, got, want)
		}
	}
}
