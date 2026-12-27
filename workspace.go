package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

// mainRef is what tug reads of a repository. Working copies are left alone,
// so changes that are not pushed do not count.
const mainRef = "refs/remotes/origin/main"

type workspace struct {
	repos   []*repo
	modules map[string]*module // by module path
	skipped []string           // repositories without an origin/main
}

type repo struct {
	name    string
	dir     string
	head    string // commit of origin/main, or of the tag to deploy
	modules []*module
	hasCI   bool
}

type module struct {
	repo     *repo
	dir      string // within the repository, "." for its root
	path     string
	latest   string            // highest released version, "" without one
	requires map[string]string // direct requirements that are not replaced
	local    bool              // replaces a module by a directory
}

// name is how the command line and the output call a module: resil, obs/telemetry.
func (m *module) name() string { return path.Join(m.repo.name, m.dir) }

// in returns the directory of the module in a checkout of its repository.
func (m *module) in(checkout string) string {
	return filepath.Join(checkout, filepath.FromSlash(m.dir))
}

// tag is the git tag of a version of the module.
func (m *module) tag(version string) string { return path.Join(m.dir, version) }

// open reads the workspace at dir, or the one around the current directory.
func open(ctx context.Context, dir string, fetch bool) (*workspace, error) {
	dir, err := findRoot(dir)
	if err != nil {
		return nil, err
	}
	gits, err := filepath.Glob(filepath.Join(dir, "*", ".git"))
	if err != nil {
		return nil, err
	}
	// A project may also be one repository.
	if own := filepath.Join(dir, ".git"); len(gits) == 0 {
		if _, err := os.Stat(own); err == nil {
			gits = []string{own}
		}
	}
	if len(gits) == 0 {
		return nil, fmt.Errorf("no repositories in %s", dir)
	}
	repos := make([]*repo, len(gits))
	errs := make([]error, len(gits))
	each(8, gits, func(i int, git string) {
		repos[i], errs[i] = readRepo(ctx, filepath.Dir(git), fetch)
	})
	if err := ctx.Err(); err != nil {
		return nil, err // rather than the same from every repository
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	w := &workspace{modules: map[string]*module{}}
	for _, r := range repos {
		if r.head == "" {
			w.skipped = append(w.skipped, r.name)
			continue
		}
		w.repos = append(w.repos, r)
		for _, m := range r.modules {
			if other := w.modules[m.path]; other != nil {
				return nil, fmt.Errorf("%s and %s are both module %s", other.name(), m.name(), m.path)
			}
			w.modules[m.path] = m
		}
	}
	return w, nil
}

// findRoot returns the directory of the project: dir, or the closest one
// around the current directory with a tug.toml or go.work, or else the
// repository it is in.
func findRoot(dir string) (string, error) {
	start, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	// go finds the modules of go.work by their real paths.
	if start, err = filepath.EvalSymlinks(start); err != nil || dir != "" {
		return start, err
	}
	for _, marks := range [][]string{{projectFile, "go.work"}, {".git"}} {
		for dir = start; ; dir = filepath.Dir(dir) {
			for _, mark := range marks {
				if _, err := os.Stat(filepath.Join(dir, mark)); err == nil {
					return dir, nil
				}
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return "", fmt.Errorf("no %s, go.work or repository in %s or above it; name the project with -C", projectFile, start)
}

// readRepo returns a repository without a head if it has no origin/main.
func readRepo(ctx context.Context, dir string, fetch bool) (*repo, error) {
	r := &repo{name: filepath.Base(dir), dir: dir}
	remotes, err := output(ctx, dir, "git", "remote")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", r.name, err)
	}
	if !slices.Contains(strings.Fields(remotes), "origin") {
		return r, nil
	}
	if fetch {
		if _, err := output(ctx, dir, "git", "fetch", "--quiet", "--tags", "origin"); err != nil {
			return nil, fmt.Errorf("%s: %w", r.name, err)
		}
	}
	head, err := output(ctx, dir, "git", "for-each-ref", "--format=%(objectname)", mainRef)
	if err != nil || head == "" {
		return r, err
	}
	r.head = head
	files, err := output(ctx, dir, "git", "ls-tree", "-r", "--name-only", r.head)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", r.name, err)
	}
	tags, err := output(ctx, dir, "git", "tag")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", r.name, err)
	}
	for file := range strings.Lines(files) {
		file = strings.TrimSpace(file)
		if ok, _ := path.Match(".github/workflows/*.y*ml", file); ok {
			r.hasCI = true
		}
		if path.Base(file) != "go.mod" || slices.Contains(strings.Split(file, "/"), "testdata") {
			continue
		}
		m, err := r.readModule(ctx, file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.name, err)
		}
		m.latest = latest(m.dir, strings.Fields(tags))
		r.modules = append(r.modules, m)
	}
	return r, nil
}

func (r *repo) readModule(ctx context.Context, file string) (*module, error) {
	data, err := output(ctx, r.dir, "git", "show", r.head+":"+file)
	if err != nil {
		return nil, err
	}
	mod, err := modfile.Parse(file, []byte(data), nil)
	if err != nil {
		return nil, err
	}
	if mod.Module == nil {
		return nil, fmt.Errorf("%s has no module line", file)
	}
	m := &module{repo: r, dir: path.Dir(file), path: mod.Module.Mod.Path, requires: map[string]string{}}
	for _, req := range mod.Require {
		if !req.Indirect {
			m.requires[req.Mod.Path] = req.Mod.Version
		}
	}
	for _, rep := range mod.Replace {
		delete(m.requires, rep.Old.Path)
		m.local = m.local || rep.New.Version == ""
	}
	return m, nil
}

// latest returns the highest version among the tags of the module in dir.
func latest(dir string, tags []string) string {
	highest := ""
	for _, tag := range tags {
		version := path.Base(tag)
		if path.Dir(tag) == dir && semver.Canonical(version) == version && semver.Prerelease(version) == "" &&
			semver.Compare(version, highest) > 0 {
			highest = version
		}
	}
	return highest
}
