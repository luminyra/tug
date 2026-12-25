package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"text/tabwriter"

	"golang.org/x/mod/semver"
)

// status reports what needs attention, reading only what is on origin/main.
func status(ctx context.Context, w *workspace, out io.Writer) error {
	unreleased, err := w.unreleased(ctx)
	if err != nil {
		return err
	}
	t := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)

	behind, count, total := w.behind()
	fmt.Fprintf(t, "Behind: %d of %d requirements within the workspace\n", count, total)
	for _, m := range behind {
		var users []string
		for _, d := range w.dependents(m.path, m.latest) {
			for _, user := range d.modules {
				users = append(users, fmt.Sprintf("%s (%s)", user.name(), user.requires[m.path]))
			}
		}
		fmt.Fprintf(t, "  %s\t%s\t%d\t%s\n", m.name(), m.latest, len(users), shorten(users, 3))
	}

	fmt.Fprintf(t, "\nUnreleased: %d modules whose code changed since their last tag\n", len(unreleased))
	for _, u := range unreleased {
		fmt.Fprintf(t, "  %s\t%s\t%d files\t%s\n", u.module.name(), u.module.latest, len(u.files), shorten(u.files, 3))
	}

	var noCI []string
	for _, r := range w.repos {
		if !r.hasCI {
			noCI = append(noCI, r.name)
		}
	}
	fmt.Fprintf(t, "\nWithout CI: %s\n", cmp.Or(strings.Join(noCI, ", "), "none"))
	if missing := w.missing(); len(missing) > 0 {
		fmt.Fprintf(t, "Required but not in the workspace, so not checked: %s\n", strings.Join(missing, ", "))
	}
	if len(w.skipped) > 0 {
		fmt.Fprintf(t, "Skipped, without an origin/main: %s\n", strings.Join(w.skipped, ", "))
	}
	return t.Flush()
}

func shorten(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:n], ", "), len(items)-n)
}

// behind returns the modules that others require at an older version, most
// lagged first, and how many of the requirements are older.
func (w *workspace) behind() (modules []*module, count, total int) {
	lag := map[*module]int{}
	for _, user := range w.modules {
		for dep, version := range user.requires {
			m := w.modules[dep]
			if m == nil || m.latest == "" {
				continue
			}
			total++
			if semver.Compare(version, m.latest) < 0 {
				lag[m]++
				count++
			}
		}
	}
	modules = slices.SortedFunc(maps.Keys(lag), func(a, b *module) int {
		return cmp.Or(cmp.Compare(lag[b], lag[a]), cmp.Compare(a.name(), b.name()))
	})
	return modules, count, total
}

// dependent is a repository with the modules in it that need an update.
type dependent struct {
	repo    *repo
	modules []*module
}

// dependents returns who requires a module at a version older than the given one.
func (w *workspace) dependents(modulePath, version string) []dependent {
	var found []dependent
	for _, r := range w.repos {
		d := dependent{repo: r}
		for _, m := range r.modules {
			if v, ok := m.requires[modulePath]; ok && semver.Compare(v, version) < 0 {
				d.modules = append(d.modules, m)
			}
		}
		if len(d.modules) > 0 {
			found = append(found, d)
		}
	}
	return found
}

// missing returns the modules of the same owner that no repository here holds.
func (w *workspace) missing() []string {
	owner := func(p string) string { return strings.Join(strings.SplitN(p+"//", "/", 3)[:2], "/") }
	found := map[string]bool{}
	for _, m := range w.modules {
		for dep := range m.requires {
			if w.modules[dep] == nil && owner(dep) == owner(m.path) {
				found[strings.TrimPrefix(dep, owner(dep)+"/")] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

type change struct {
	module *module
	files  []string
}

// unreleased returns the released modules whose Go code, apart from tests and
// examples, differs from their latest tag. Updates of go.mod alone do not
// count: whoever uses the module picks its dependencies' versions anyway.
func (w *workspace) unreleased(ctx context.Context) ([]change, error) {
	found := make([][]change, len(w.repos))
	errs := make([]error, len(w.repos))
	each(8, w.repos, func(i int, r *repo) {
		for _, m := range r.modules {
			if m.latest == "" {
				continue
			}
			diff, err := output(ctx, r.dir, "git", "diff", "--name-only", "refs/tags/"+m.tag(m.latest), r.head, "--", m.dir)
			if err != nil {
				errs[i] = fmt.Errorf("%s: %w", r.name, err)
				return
			}
			var files []string
			for file := range strings.Lines(diff) {
				if file = strings.TrimSpace(file); isCode(file) && r.owner(file) == m {
					files = append(files, file)
				}
			}
			if len(files) > 0 {
				found[i] = append(found[i], change{m, files})
			}
		}
	})
	return slices.Concat(found...), errors.Join(errs...)
}

func isCode(file string) bool {
	dirs := strings.Split(path.Dir(file), "/")
	return path.Ext(file) == ".go" && !strings.HasSuffix(file, "_test.go") &&
		!slices.Contains(dirs, "testdata") && !slices.Contains(dirs, "examples")
}

// owner returns the innermost module that holds a file.
func (r *repo) owner(file string) *module {
	var owner *module
	for _, m := range r.modules {
		if (m.dir == "." || strings.HasPrefix(file, m.dir+"/")) && (owner == nil || len(m.dir) > len(owner.dir) || owner.dir == ".") {
			owner = m
		}
	}
	return owner
}
