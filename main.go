// Command tug releases Go modules that live in many repositories, and moves
// the modules that depend on them to the new version.
//
//	tug status                       what is behind, unreleased or without CI
//	tug release resil v0.9.0         print what the release would do
//	tug release resil v0.9.0 -yes    do it
//	tug deploy ward v0.27.0 host     print how the service would get there
//	tug up                           run the services on this machine
//
// It runs in a workspace: a directory with a go.work file whose direct
// children are clones of the repositories. There is nothing to configure.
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
	"syscall"
)

const usage = `tug releases Go modules and updates the repositories that depend on them.

  tug status [-offline]
        List dependencies that are behind, modules with unreleased changes,
        and repositories without CI. Changes nothing.

  tug release <module> <version> [-yes] [-j n]
        Release a module, such as "resil v0.9.0" or "obs/telemetry v0.11.0",
        and require it in every repository that uses an older version.
        Prints the plan; -yes carries it out. For a version that is already
        released, only the dependents are updated.

  tug deploy <service> <version> <host> [-yes]
        Run a released version of a service on a host, which ssh reaches as
        root or as a user with sudo, under systemd. The previous version
        comes back if this one does not get ready and stay up. Deploy an
        older version to go back to it. Prints the plan; -yes carries it out.

  tug up [service...]
        Run the services on this machine, all of them or those named and
        ward, as plain binaries built from the working copies. Starts the
        containers they need with Docker Compose. Run it again after a
        change: only the services that changed are restarted.

  tug down [service...]
        Stop them. The containers go on.

  tug ps
        List them, and where they are reached.

All take -C <dir>, the workspace, by default found from the current directory.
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
	case "deploy":
		yes := flags.Bool("yes", false, "")
		names, err := parse(flags, args[1:])
		if err != nil {
			return err
		}
		if len(names) != 3 {
			return fmt.Errorf("%w: tug deploy <service> <version> <host> [-yes]", errUsage)
		}
		root, err := findRoot(*dir)
		if err != nil {
			return err
		}
		return deploy(ctx, root, names[0], names[1], names[2], *yes, out)
	case "up", "down", "ps":
		names, err := parse(flags, args[1:])
		if err != nil {
			return err
		}
		root, err := findRoot(*dir)
		if err != nil {
			return err
		}
		l, err := newLocal(root, out)
		if err != nil {
			return err
		}
		switch {
		case args[0] == "up":
			return l.up(ctx, names)
		case args[0] == "down":
			return l.down(names)
		case len(names) != 0:
			return fmt.Errorf("%w: ps takes no arguments", errUsage)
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
