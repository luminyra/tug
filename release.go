package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	modpath "golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// How long a new tag may take to appear on the module proxy.
var (
	proxyTimeout  = 5 * time.Minute
	proxyInterval = 10 * time.Second
)

// release tags a version of a module and requires it in its dependents. A
// version that is already the latest is not tagged again, so an interrupted
// release continues when it is run again.
func release(ctx context.Context, w *workspace, name, version string, yes bool, jobs int, out io.Writer) error {
	m := w.find(name)
	if m == nil {
		return fmt.Errorf("%w: no module %s in the workspace", errUsage, name)
	}
	if err := checkVersion(m, version); err != nil {
		return err
	}
	tagged := version == m.latest
	ready := true
	if tagged {
		if err := checkTagPushed(ctx, m, version); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s %s is already released; only its dependents are updated.\n", m.name(), version)
	} else {
		fmt.Fprintf(out, "Release %s %s, after %s, from %.7s\n", m.name(), version, orElse(m.latest, "no earlier version"), m.repo.head)
		for _, g := range gates(ctx, m, version) {
			mark := "ok  "
			if g.err != nil {
				mark, ready = "FAIL", false
			}
			fmt.Fprintf(out, "  %s  %s\n", mark, g.name)
			if g.err != nil {
				fmt.Fprintf(out, "        %v\n", g.err)
			}
		}
	}

	// A repository with local work is left for later: pushing to its main
	// would make whoever works there rebase.
	var dependents []dependent
	var busy []string
	for _, d := range w.dependents(m.path, version) {
		if err := checkPushed(ctx, d.repo); err != nil {
			busy = append(busy, fmt.Sprintf("  %s: %v\n", d.repo.name, err))
			continue
		}
		dependents = append(dependents, d)
	}
	fmt.Fprintf(out, "Update %d repositories\n", len(dependents))
	for _, d := range dependents {
		var users []string
		for _, user := range d.modules {
			users = append(users, fmt.Sprintf("%s (%s)", user.name(), user.requires[m.path]))
		}
		fmt.Fprintf(out, "  %s\n", strings.Join(users, ", "))
	}
	if len(busy) > 0 {
		fmt.Fprintf(out, "Skip %d repositories; run the same command again once they are pushed\n%s", len(busy), strings.Join(busy, ""))
	}
	if !ready {
		return errors.New("not ready to release; nothing was changed")
	}
	if !yes {
		fmt.Fprintln(out, "Nothing was changed. Add -yes to carry this out.")
		return nil
	}

	tmp, err := os.MkdirTemp("", "tug-")
	if err != nil {
		return err
	}
	if !tagged {
		fmt.Fprintf(out, "Checking %s\n", m.repo.name)
		dir := filepath.Join(tmp, "release")
		if err := prepare(ctx, dir, m); err != nil {
			return fmt.Errorf("%w\nThe version was not released. The checkout is kept in %s", err, dir)
		}
		// A push that fails may still have arrived, if the connection broke.
		if err := pushTag(ctx, dir, m, version); err != nil {
			return fmt.Errorf("%w\nRun the same command again: it continues from what is on origin", err)
		}
		fmt.Fprintf(out, "Released %s %s\n", m.name(), version)
	}
	if len(dependents) > 0 {
		fmt.Fprintf(out, "Waiting for %s@%s on the module proxy\n", m.path, version)
		if err := waitForProxy(ctx, tmp, m.path+"@"+version); err != nil {
			return fmt.Errorf("%w\n%s is tagged. Run the same command again to update its dependents", err, version)
		}
	}
	if err := update(ctx, tmp, m, version, dependents, jobs, out); err != nil {
		return err
	}
	return os.RemoveAll(tmp)
}

// find accepts a module's path as well as its short name.
func (w *workspace) find(name string) *module {
	for _, m := range w.modules {
		if m.name() == name || m.path == name {
			return m
		}
	}
	return nil
}

// checkVersion accepts the latest version and the three that may follow it. A
// published version can never be taken back, so a typo such as v0.90.0 must
// not get through.
func checkVersion(m *module, version string) error {
	if err := checkRelease(version); err != nil {
		return err
	}
	if err := modpath.Check(m.path, version); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if m.latest == "" || version == m.latest {
		return nil
	}
	var major, minor, patch int
	if _, err := fmt.Sscanf(m.latest, "v%d.%d.%d", &major, &minor, &patch); err != nil {
		return fmt.Errorf("%s: tag %s: %w", m.name(), m.latest, err)
	}
	next := []string{
		fmt.Sprintf("v%d.%d.%d", major, minor, patch+1),
		fmt.Sprintf("v%d.%d.0", major, minor+1),
		fmt.Sprintf("v%d.0.0", major+1),
	}
	if !slices.Contains(next, version) {
		return fmt.Errorf("%w: %s is at %s, so the next version is one of %s", errUsage, m.name(), m.latest, strings.Join(next, ", "))
	}
	return nil
}

func checkRelease(version string) error {
	if semver.Canonical(version) != version || semver.Prerelease(version) != "" {
		return fmt.Errorf("%w: %q is not a version such as v1.2.3", errUsage, version)
	}
	return nil
}

type gate struct {
	name string
	err  error
}

func gates(ctx context.Context, m *module, version string) []gate {
	return []gate{
		{"everything is committed and pushed", checkPushed(ctx, m.repo)},
		{"CI passed", checkCI(ctx, m.repo)},
		{"CHANGELOG.md has the version", checkChangelog(ctx, m, version)},
	}
}

// checkPushed guards against releasing without a change that is still local.
// In a jj repository HEAD is the parent of the working copy commit, so git
// sees the changes in both.
func checkPushed(ctx context.Context, r *repo) error {
	changed, err := output(ctx, r.dir, "git", "--no-optional-locks", "status", "--porcelain")
	if err != nil {
		return err
	}
	if changed != "" {
		return fmt.Errorf("%s has uncommitted changes", r.dir)
	}
	refs, err := output(ctx, r.dir, "git", "for-each-ref", "--format=%(refname)", "refs/heads/main")
	if err != nil {
		return err
	}
	args := append([]string{"rev-list", "--count", "HEAD"}, strings.Fields(refs)...)
	ahead, err := output(ctx, r.dir, "git", append(args, "--not", r.head)...)
	if err != nil {
		return err
	}
	if ahead != "0" {
		return fmt.Errorf("%s commits are not on origin/main", ahead)
	}
	return nil
}

func checkCI(ctx context.Context, r *repo) error {
	data, err := output(ctx, r.dir, "gh", "run", "list", "--workflow", "ci.yml", "--commit", r.head, "--limit", "1", "--json", "status,conclusion")
	if err != nil {
		return err
	}
	var runs []struct{ Status, Conclusion string }
	if err := json.Unmarshal([]byte(data), &runs); err != nil {
		return fmt.Errorf("gh run list: %w", err)
	}
	switch {
	case len(runs) == 0:
		return fmt.Errorf("no run of ci.yml for %.7s", r.head)
	case runs[0].Status != "completed":
		return fmt.Errorf("the run for %.7s is %s", r.head, runs[0].Status)
	case runs[0].Conclusion != "success":
		return fmt.Errorf("the run for %.7s ended in %s", r.head, runs[0].Conclusion)
	}
	return nil
}

// checkChangelog looks for the line that names the tags of an entry:
// Released as `v0.9.2`, `nats/v0.3.1`.
func checkChangelog(ctx context.Context, m *module, version string) error {
	data, err := output(ctx, m.repo.dir, "git", "show", m.repo.head+":CHANGELOG.md")
	if err != nil {
		return err
	}
	tag := "`" + m.tag(version) + "`"
	for line := range strings.Lines(data) {
		if strings.HasPrefix(line, "Released as ") && strings.Contains(line, tag) {
			return nil
		}
	}
	return fmt.Errorf("no line \"Released as %s.\" on origin/main", tag)
}

// checkTagPushed tells a released version from a tag that is only local.
func checkTagPushed(ctx context.Context, m *module, version string) error {
	ref := "refs/tags/" + m.tag(version)
	found, err := output(ctx, m.repo.dir, "git", "ls-remote", "origin", ref)
	if err != nil {
		return err
	}
	if found == "" {
		return fmt.Errorf("%s has the tag %s, but origin does not; push it or delete it", m.repo.dir, m.tag(version))
	}
	return nil
}

// prepare makes a clean checkout for the release and checks it.
func prepare(ctx context.Context, dir string, m *module) error {
	if err := checkout(ctx, m.repo, dir); err != nil {
		return err
	}
	return verify(ctx, dir, []*module{m})
}

func pushTag(ctx context.Context, dir string, m *module, version string) error {
	tag := m.tag(version)
	if _, err := output(ctx, dir, "git", "tag", "-a", tag, "-m", tag, m.repo.head); err != nil {
		return err
	}
	_, err := output(ctx, dir, "git", "push", "--quiet", "origin", "refs/tags/"+tag)
	return err
}

// checkout puts the head of a repository in dir. The clone borrows the
// objects of the repository it comes from, but pushes to that one's origin.
func checkout(ctx context.Context, r *repo, dir string) error {
	url, err := output(ctx, r.dir, "git", "remote", "get-url", "origin")
	if err != nil {
		return err
	}
	if _, err := output(ctx, r.dir, "git", "clone", "--quiet", "--shared", "--no-checkout", "--no-tags", r.dir, dir); err != nil {
		return err
	}
	commands := [][]string{
		{"remote", "set-url", "origin", url},
		{"checkout", "--quiet", "-B", "main", r.head},
	}
	// Some repositories commit under an identity of their own.
	for _, key := range []string{"user.name", "user.email"} {
		if value, err := output(ctx, r.dir, "git", "config", key); err == nil {
			commands = append(commands, []string{"config", key, value})
		}
	}
	for _, args := range commands {
		if _, err := output(ctx, dir, "git", args...); err != nil {
			return err
		}
	}
	return nil
}

// verify runs the checks of a repository, and go vet in the given modules:
// not every make check visits every module, and each must at least compile.
func verify(ctx context.Context, dir string, modules []*module) error {
	if err := makeCheck(ctx, dir); err != nil {
		return err
	}
	for _, m := range modules {
		if _, err := output(ctx, m.in(dir), "go", "vet", "./..."); err != nil {
			return fmt.Errorf("%s: %w", m.name(), err)
		}
	}
	return nil
}

// makeCheck runs make check. It writes to a log beside the checkout, whose
// last lines the error carries.
func makeCheck(ctx context.Context, dir string) error {
	log := dir + ".log"
	file, err := os.Create(log)
	if err != nil {
		return err
	}
	defer file.Close()
	cmd := command(ctx, dir, "make", "check")
	cmd.Stdout, cmd.Stderr = file, file
	if err := cmd.Run(); err != nil {
		data, _ := os.ReadFile(log)
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		tail := strings.Join(lines[max(0, len(lines)-10):], "\n    ")
		return fmt.Errorf("make check: %w, see %s\n    %s", err, log, tail)
	}
	return nil
}

func waitForProxy(ctx context.Context, dir, version string) error {
	deadline := time.Now().Add(proxyTimeout)
	for {
		_, err := output(ctx, dir, "go", "mod", "download", version)
		if err == nil || ctx.Err() != nil || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(proxyInterval):
		}
	}
}

// update moves every dependent to the version. One that fails its checks is
// left as it was, and does not hold up the others.
func update(ctx context.Context, tmp string, m *module, version string, dependents []dependent, jobs int, out io.Writer) error {
	var mu sync.Mutex
	var failed []string
	each(jobs, dependents, func(_ int, d dependent) {
		start := time.Now()
		dir := filepath.Join(tmp, "update", d.repo.name)
		err := updateOne(ctx, dir, m, version, d)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			failed = append(failed, d.repo.name)
			fmt.Fprintf(out, "  FAIL  %s, see the checkout in %s\n    %v\n", d.repo.name, dir, err)
			return
		}
		// Left behind, these only take up space until the system clears them.
		_ = errors.Join(os.RemoveAll(dir), os.Remove(dir+".log"))
		fmt.Fprintf(out, "  ok    %s, pushed after %s\n", d.repo.name, time.Since(start).Round(time.Second))
	})
	if len(failed) > 0 {
		slices.Sort(failed)
		return fmt.Errorf("%d of %d repositories failed to move to %s %s: %s", len(failed), len(dependents), m.name(), version, strings.Join(failed, ", "))
	}
	return nil
}

// downloads keeps go commands that fetch modules apart: for versions that are
// not tagged, two at once can break each other's git repository in the cache.
var downloads sync.Mutex

func updateOne(ctx context.Context, dir string, m *module, version string, d dependent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if err := checkout(ctx, d.repo, dir); err != nil {
		return err
	}
	changed, err := require(ctx, dir, m, version, d)
	if err != nil {
		return err
	}
	if err := verify(ctx, dir, changed); err != nil {
		return err
	}
	// Only what go get and go mod tidy wrote, not what the checks left behind.
	for _, c := range changed {
		for _, file := range []string{"go.mod", "go.sum"} {
			if _, err := os.Stat(filepath.Join(c.in(dir), file)); err != nil {
				continue // a module without outside requirements has no go.sum
			}
			if _, err := output(ctx, c.in(dir), "git", "add", "--", file); err != nil {
				return err
			}
		}
	}
	if _, err := output(ctx, dir, "git", "commit", "--quiet", "-m", "Require "+m.name()+" "+version); err != nil {
		return err
	}
	_, err = output(ctx, dir, "git", "push", "--quiet", "origin", "HEAD:refs/heads/main")
	return err
}

// require moves the modules of a checkout to the version, and returns those
// whose go.mod or go.sum may have changed.
func require(ctx context.Context, dir string, m *module, version string, d dependent) ([]*module, error) {
	downloads.Lock()
	defer downloads.Unlock()
	for _, user := range d.modules {
		if _, err := output(ctx, user.in(dir), "go", "get", m.path+"@"+version); err != nil {
			return nil, err
		}
	}
	// Modules that replace a neighbor by its directory, as integration tests
	// do, take over its new requirements.
	changed := slices.Clone(d.modules)
	for _, other := range d.repo.modules {
		if other.local && !slices.Contains(changed, other) {
			changed = append(changed, other)
		}
	}
	for _, c := range changed {
		if _, err := output(ctx, c.in(dir), "go", "mod", "tidy"); err != nil {
			return nil, err
		}
	}
	return changed, nil
}
