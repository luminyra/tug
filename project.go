package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// projectFile describes the services of a project. Paths in it are relative
// to the directory it is in.
const projectFile = "tug.toml"

type project struct {
	root     string
	Compose  string              `toml:"compose"`
	Dev      *devConfig          `toml:"dev"`
	Services map[string]*service `toml:"services"`
}

// devConfig holds optional defaults for tug dev.
type devConfig struct {
	Host    string   `toml:"host"`
	Dir     string   `toml:"dir"`
	Exclude []string `toml:"exclude"`
}

// service is a program of the project. Its name is that of its unit, user
// and directories on a host.
type service struct {
	name string
	// Package is the directory of the main package.
	Package string `toml:"package"`
	// Args is the command line, where {config} is the configuration file.
	Args []string `toml:"args"`

	// The rest is for tug up alone.
	Config   string   `toml:"config"`   // the configuration, used where it is
	Template string   `toml:"template"` // or what to write it from, once
	Address  string   `toml:"address"`  // shown to whoever wants to reach it
	After    []string `toml:"after"`    // services that have to be ready first
	Setup    string   `toml:"setup"`    // a script to run once it is ready
}

const configArg = "{config}"

func readProject(root string) (*project, error) {
	p := &project{root: root}
	file := filepath.Join(root, projectFile)
	meta, err := toml.DecodeFile(file, p)
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return nil, fmt.Errorf("%s: unknown setting %s", file, unknown[0])
	}
	if p.Dev != nil {
		if strings.HasPrefix(p.Dev.Host, "-") {
			return nil, fmt.Errorf("%s: dev.host: %q is not a host", file, p.Dev.Host)
		}
		if p.Dev.Dir != "" && !strings.HasPrefix(p.Dev.Dir, "/") {
			return nil, fmt.Errorf("%s: dev.dir: %q must be an absolute path", file, p.Dev.Dir)
		}
	}
	for name, s := range p.Services {
		s.name = name
		if err := p.check(s); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", file, name, err)
		}
	}
	if _, err := p.waves(p.names()); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return p, nil
}

func (p *project) check(s *service) error {
	if !serviceName.MatchString(s.name) {
		return errors.New("not the name of a service: use a-z, 0-9 and -")
	}
	if s.Package == "" {
		s.Package = p.defaultPackage(s.name)
	}
	for _, file := range []string{s.Package, s.Config, s.Template, s.Setup} {
		if file != "" && !filepath.IsLocal(file) {
			return fmt.Errorf("%q is not a path inside the project", file)
		}
	}
	if s.Config != "" && s.Template != "" {
		return errors.New("has both config and template")
	}
	for _, arg := range s.Args {
		if arg != configArg && !plainArg.MatchString(arg) {
			return fmt.Errorf("tug cannot pass the argument %q to systemd", arg)
		}
	}
	for _, other := range s.After {
		if p.Services[other] == nil {
			return fmt.Errorf("is after %q, which is not a service here", other)
		}
	}
	return nil
}

// defaultPackage is cmd/<name> of the project, or of the repository <name> in
// a workspace of many.
func (p *project) defaultPackage(name string) string {
	if _, err := os.Stat(filepath.Join(p.root, name, ".git")); err == nil {
		return path.Join(name, "cmd", name)
	}
	return path.Join("cmd", name)
}

// service returns a service by its name. One that tug.toml does not list has
// the defaults.
func (p *project) service(name string) (*service, error) {
	if s := p.Services[name]; s != nil {
		return s, nil
	}
	if !serviceName.MatchString(name) {
		return nil, fmt.Errorf("%w: %q is not the name of a service", errUsage, name)
	}
	s := &service{name: name, Package: p.defaultPackage(name)}
	if _, err := os.Stat(filepath.Join(p.root, s.Package)); err != nil {
		return nil, fmt.Errorf("%w: no service %s: neither %s nor a directory %s", errUsage, name, projectFile, s.Package)
	}
	return s, nil
}

func (p *project) names() []string { return slices.Sorted(maps.Keys(p.Services)) }

// waves orders services, and those they come after, so that each wave only
// needs the ones before it.
func (p *project) waves(names []string) ([][]*service, error) {
	wanted := map[string]bool{}
	var want func(string)
	want = func(name string) {
		if !wanted[name] {
			wanted[name] = true
			for _, other := range p.Services[name].After {
				want(other)
			}
		}
	}
	for _, name := range names {
		want(name)
	}
	var waves [][]*service
	placed := map[string]bool{}
	for len(placed) < len(wanted) {
		var wave []*service
		for _, name := range slices.Sorted(maps.Keys(wanted)) {
			s := p.Services[name]
			if !placed[name] && !slices.ContainsFunc(s.After, func(o string) bool { return !placed[o] }) {
				wave = append(wave, s)
			}
		}
		if len(wave) == 0 {
			return nil, errors.New("services wait for each other in a circle, by their after")
		}
		for _, s := range wave {
			placed[s.name] = true
		}
		waves = append(waves, wave)
	}
	return waves, nil
}

// repo returns the directory of the repository that a service is in, and the
// path of its package there.
func (p *project) repo(ctx context.Context, s *service) (dir, pkg string, err error) {
	at := filepath.Join(p.root, s.Package)
	if _, err := os.Stat(at); err != nil {
		return "", "", fmt.Errorf("%s: %w", s.name, err)
	}
	up, err := output(ctx, at, "git", "rev-parse", "--show-cdup")
	if err != nil {
		return "", "", fmt.Errorf("%s: %w", s.name, err)
	}
	dir = filepath.Join(at, up)
	pkg, err = filepath.Rel(dir, at)
	return dir, filepath.ToSlash(pkg), err
}

// command is the command line of a service, whose configuration is at config.
// Without args it is that of the image, if the repository has a Dockerfile.
func (s *service) command(dockerfile, config string) ([]string, error) {
	if s.Args == nil {
		return serviceArgs(s.name, dockerfile)
	}
	args := slices.Clone(s.Args)
	for i, arg := range args {
		if arg == configArg {
			args[i] = config
		}
	}
	return args, nil
}

func hostConfig(name string) string { return "/etc/" + name + "/" + name + ".toml" }

// moduleOf returns the module that a package belongs to: the one in the
// closest directory above it.
func (r *repo) moduleOf(pkg string) *module {
	for dir := pkg; ; dir = path.Dir(dir) {
		for _, m := range r.modules {
			if m.dir == dir {
				return m
			}
		}
		if dir == "." {
			return nil
		}
	}
}
