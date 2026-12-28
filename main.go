// Command tug takes Go services from the working copy to a host, and releases
// the modules they are made of.
//
//	tug up                           run a project's services on this machine
//	tug deploy card host             print how origin/main would get to a host
//	tug deploy ward v0.27.0 host     the same for a released version
//	tug status                       what is behind, unreleased or without CI
//	tug release resil v0.9.0         print what the release would do
//	tug release resil v0.9.0 -yes    do it
//
// A project is a repository, or a directory whose children are repositories
// that a go.work file joins. Its tug.toml, if any, describes its services.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
)

const usage = `tug runs, deploys and releases Go services and modules.

  tug up [service...]
        Run the services of tug.toml on this machine, all of them or those
        named, as plain binaries built from the working copy. Starts the
        containers they need with Docker Compose. Run it again after a
        change: only the services that changed are restarted.

  tug down [service...]
        Stop them. The containers go on.

  tug ps [-json]
        List them, and where they are reached.
        With -json, print a snapshot of local processes and their dependencies.

  tug deploy <service>[,<service>...] [version] <host> [-yes]
        Run a service on a host, which ssh reaches as root or as a user with
        sudo, under systemd. The version is a released one, such as v1.2.3,
        a commit of origin/main (default latest), or sha256-<hex> for a
        pre-staged executable with explicit args in tug.toml. The previous
        version comes back if this one does not get ready and stay up.
        Deploy an older version to go back to it. Prints the plan; -yes
        carries it out.

  tug status [-offline]
        List dependencies that are behind, modules with unreleased changes,
        and repositories without CI. Changes nothing.

  tug release <module> <version> [-yes] [-j n]
        Release a module, such as "resil v0.9.0" or "obs/telemetry v0.11.0",
        and require it in every repository that uses an older version.
        Prints the plan; -yes carries it out. For a version that is already
        released, only the dependents are updated.

  tug dev <sync|run|pull|sh|ls|gc> [flags]
        Sync this working copy to an isolated worktree directory on a remote
        build host (default "dev"), run builds or tests there in the matching
        subdirectory with isolated COMPOSE_PROJECT_NAME and concurrency locks,
        pull artifacts back, and clean stale remote worktrees.

All take -C <dir>, the project, by default found from the current directory.
`

// errUsage marks mistakes in the command line, which exit with status 2.
var errUsage = errors.New("usage")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	interrupted := ctx.Err() != nil
	stop()
	switch {
	case err == nil:
	case interrupted:
		fmt.Fprintf(os.Stderr, "tug: interrupted: %v\n", err)
		os.Exit(130)
	case errors.Is(err, errUsage):
		fmt.Fprintf(os.Stderr, "tug: %v\nRun tug help for the commands.\n", err)
		os.Exit(2)
	default:
		fmt.Fprintf(os.Stderr, "tug: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	isHelp := func(arg string) bool { return arg == "-h" || arg == "-help" || arg == "--help" }
	if len(args) == 0 || args[0] == "help" || slices.ContainsFunc(args, isHelp) {
		_, err := io.WriteString(out, usage)
		return err
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("C", "", "")
	switch args[0] {
	case "dev":
		return runDev(ctx, args[1:], out)
	case "status":
		offline := flags.Bool("offline", false, "")
		names, err := parse(flags, args[1:])
		if err != nil {
			return err
		}
		if len(names) != 0 {
			return fmt.Errorf("%w: status takes no arguments", errUsage)
		}
		w, err := open(ctx, *dir, !*offline)
		if err != nil {
			return err
		}
		return status(ctx, w, out)
	case "release":
		yes := flags.Bool("yes", false, "")
		jobs := flags.Int("j", 2, "")
		names, err := parse(flags, args[1:])
		if err != nil {
			return err
		}
		if len(names) != 2 || *jobs < 1 {
			return fmt.Errorf("%w: tug release <module> <version> [-yes] [-j n]", errUsage)
		}
		w, err := open(ctx, *dir, true)
		if err != nil {
			return err
		}
		return release(ctx, w, names[0], names[1], *yes, *jobs, out)
	case "deploy", "up", "down", "ps":
		var yes, asJSON bool
		if args[0] == "deploy" {
			flags.BoolVar(&yes, "yes", false, "")
		}
		if args[0] == "ps" {
			flags.BoolVar(&asJSON, "json", false, "")
		}
		names, err := parse(flags, args[1:])
		if err != nil {
			return err
		}
		root, err := findRoot(*dir)
		if err != nil {
			return err
		}
		p, err := readProject(root)
		if err != nil {
			return err
		}
		if args[0] == "deploy" {
			var services, version, host string
			switch len(names) {
			case 2:
				services, host = names[0], names[1]
			case 3:
				services, version, host = names[0], names[1], names[2]
			default:
				return fmt.Errorf("%w: tug deploy <service>[,<service>...] [version] <host> [-yes]", errUsage)
			}
			return deploy(ctx, p, strings.Split(services, ","), version, host, yes, out)
		}
		if args[0] == "ps" && len(names) != 0 {
			return fmt.Errorf("%w: ps takes no arguments", errUsage)
		}
		if asJSON {
			l, err := localProject(p, out)
			if err != nil {
				return err
			}
			return l.snapshot()
		}
		l, err := newLocal(p, out)
		if err != nil {
			return err
		}
		switch {
		case args[0] == "up":
			return l.up(ctx, names)
		case args[0] == "down":
			return l.down(names)
		}
		return l.ps()
	}
	return fmt.Errorf("%w: unknown command %q", errUsage, args[0])
}

// parse reads flags before, between and after the arguments, which it returns.
func parse(flags *flag.FlagSet, args []string) ([]string, error) {
	var names []string
	for {
		if err := flags.Parse(args); err != nil {
			return nil, fmt.Errorf("%w: %w", errUsage, err)
		}
		if flags.NArg() == 0 {
			return names, nil
		}
		names = append(names, flags.Arg(0))
		args = flags.Args()[1:]
	}
}
