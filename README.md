<img align="right" src="https://images.luminyra.dev/luminyra/github/tug/logo-v5.webp" alt="A teal tugboat with a red funnel." width="96" height="96">

# tug

tug takes Go services from your working copy to a server, and releases the modules they are made of. It runs all services of a project on your machine, puts them on Linux hosts as plain binaries, and moves the modules that depend on a library to its new version. It is one command without a server or a database. Versions come from the git tags and commits, dependencies from the `go.mod` files.

<p align="center"><img src="https://images.luminyra.dev/luminyra/github/tug/cover.webp" alt="A tugboat tows a barge carrying two wooden crates." width="640"></p>

## Install

```sh
make install
```

tug needs Go 1.27 and git; `tug up` also Docker with Compose if the project has containers, `tug deploy` ssh, and `tug release` make and [gh](https://cli.github.com), signed in.

A project is one repository, or a directory whose children are the clones of many, joined by a `go.work` file. Run tug anywhere in it, or name it with `-C`. It works beside jj.

A service is a program built on [srv](https://github.com/luminyra/srv) v0.10.0 or later, or any other that tells systemd when it is ready, as `sd_notify` does.

## Describe the services

A service `card` whose program is in `cmd/card`, or in a workspace of many repositories `card/cmd/card`, and that takes `-config <file>`, can be deployed as it is. For anything else, and for `tug up`, put a `tug.toml` at the root of the project:

```toml
compose = "deploy/compose.yaml"      # the containers that tug up starts

[services.shop-card]                 # the name of its unit, user and directories on a host
package = "services/cmd/card"        # the directory of its main package
args = ["-config", "{config}"]       # {config} is its configuration file

# For tug up alone:
config = "deploy/card.local.toml"    # its configuration on this machine
address = "http://127.0.0.1:8080"    # shown by tug ps
after = ["shop-auth"]                # services that have to be ready first
```

Without `args`, a service gets those of the `CMD` in the repository's `Dockerfile`, or else `-config {config}`. Paths are relative to `tug.toml`.

## Run a project on your machine

```sh
tug up                 # all services
tug up shop-card       # this one, and those it comes after
tug ps                 # which run, and where they are reached
tug ps -json           # read-only snapshot for deck
tug down               # stop them; the containers go on
```

`tug up` starts the containers, builds the services from the working copy, uncommitted changes included, and waits until each says that it is ready. For one that does not, it prints the end of its log. Run it again after a change: it restarts the services whose binary or configuration changed, and leaves the others alone. They go on when the terminal closes, but do not come back by themselves after a crash or a reboot. It works on macOS and Linux.

Logs are in `.tug/<service>/log` at the root of the project. `.tug` ignores itself in git.

For the Tug page in deck, run `tug ps -json` on the machine that runs the project. The output has a UTC `observedAt` time and a `services` list with each service's `name`, `pid` (zero if no matching process was found), optional `after` dependencies and optional HTTP or WebSocket origin in `address`. It omits credentials, paths, query strings, fragments, arguments and logs. It does not read the secret store. A running process alone does not establish readiness.

To keep the snapshot current, run the following periodically in the project directory as the account that runs Fleet. Set `FLEET_TUG_SNAPSHOT` to the same absolute file path in a private directory for both the exporter and Fleet. The rename lets readers see a complete snapshot even during a refresh.

```sh
umask 077
file=$(mktemp "${FLEET_TUG_SNAPSHOT:?set the snapshot path}.XXXXXX") || exit 1
trap 'rm -f "$file"' EXIT
tug ps -json > "$file" && mv "$file" "$FLEET_TUG_SNAPSHOT"
```

**Configurations with secrets.** Instead of `config`, a service may have a `template`, from which tug writes `.tug/<service>/<service>.toml` once. It keeps your edits; delete the file to get a new one. Templates are Go's [text/template](https://pkg.go.dev/text/template) with

- `{{secret "name"}}`, 32 random bytes in base64, the same wherever the name is used;
- `{{ecKey "name"}}`, a P-256 private key in PEM;
- `{{dir}}`, the service's directory in `.tug`;
- `{{value "name"}}`, what a setup script printed.

**Setup scripts.** `setup = "deploy/setup.sh"` names a script that sh runs whenever its service is ready, before those after it start. It gets every secret and value as a variable, such as `TUG_ADMIN_TOKEN` for `admin_token`, and prints new values as `name=value` lines. It has to do nothing the second time.

[`examples/luminyra`](examples/luminyra) uses all of this for the fourteen services of the Luminyra platform.

## See what needs attention

This and releases read `origin/main` of each repository, never a working copy.

```sh
tug status            # fetches first
tug status -offline   # with what was fetched before
```

It lists the modules that others require at an older version, the modules whose Go code changed since their last tag, and the repositories without CI. Tests, examples and updates of `go.mod` alone do not count as unreleased changes.

## Release

```sh
tug release resil v0.8.2         # print the plan, change nothing
tug release resil v0.8.2 -yes    # carry it out
tug release obs/telemetry v0.10.1
```

First add the entry to `CHANGELOG.md`, with its line ``Released as `v0.8.2`.``, and push it. Then tug

1. refuses unless everything is pushed, CI passed on `origin/main`, and the changelog has the version. Any canonical Go module version may be released, including prereleases and versions that skip earlier numbers;
2. runs `make check` on a clean checkout, and `go vet` in the module in case `make check` leaves it out, then pushes the tag;
3. waits until the module proxy serves the version;
4. in each repository that requires an older version, runs `go get`, `go mod tidy` and the same checks, and pushes the commit to `main` if they pass.

<p align="center"><a href="https://images.luminyra.dev/luminyra/github/tug/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/tug/demo.webp" alt="After releasing resil v0.8.2, tug pushes updates that pass checks, keeps failed checkouts and skips repositories with unpushed work." width="760"></a></p>

A repository whose checks fail is not pushed. tug names it and keeps its checkout and log. One with uncommitted or unpushed work is skipped. Run the same command again to finish those: a version that is already released is not tagged again. So to catch up with a release of the past, name the latest version:

```sh
tug release resil v0.8.1 -yes
```

`-j` sets how many repositories are checked at once, 2 by default. Some checks start databases in Docker.

## Deploy a service

```sh
tug deploy shop-card gw1              # print the plan for the latest commit of origin/main
tug deploy shop-card gw1 -yes         # carry it out
tug deploy shop-card,shop-work gw1    # several, one after the other
tug deploy shop-card 1f0c9a2 gw1      # a certain commit
tug deploy quay v0.19.0 gw1           # a released version
```

An application is deployed from `main` and needs no tags. A commit that is not on `origin/main` is refused. For a tag, tug takes that of the service's module, or of the whole repository.

For a separately built executable, declare explicit `args` in tug.toml and stage a trusted, executable file at `/opt/<service>/sha256-<digest>/<service>` on the host. Use `tug deploy <service> sha256-<digest> gw1` with its full lowercase SHA-256. Tug verifies the digest during planning and again under the deployment lock. This skips source and build checks. Verify the target architecture, provenance and systemd readiness support before staging.

`gw1` is a host that `ssh gw1` reaches as root, or as a user whose `sudo` asks for no password. It needs systemd and an x86_64 or arm64 processor, but neither Go nor Docker. Put the configuration at `/etc/<service>/<service>.toml` first; environment variables may go to `/etc/<service>/<service>.env`. tug then

1. builds the service from a clean checkout, on your machine, against the versions in its `go.mod`, and the modules beside it if the repository itself has a `go.work`;
2. uploads it to `/opt/<service>/<version>/<service>`; the version of a commit is its time and hash, such as `20261227104512-1f0c9a2b3c4d`;
3. writes the unit `<service>.service` next to it, and the first time creates the user `<service>`;
4. points `/opt/<service>/current` to the version, which switches the binary and the unit together, and restarts the service;
5. brings the previous version back if the service does not tell systemd within 90 seconds that it is ready, or if it exits in the 5 seconds after that. The services after it are then left as they are.

[srv](https://github.com/luminyra/srv) tells systemd once every startup step, such as migrations, is done. A service released with srv v0.9.0 or older does not, and tug refuses it.

Change the unit with `systemctl edit <service>`, which every version keeps. A service whose migrations take long needs a higher `TimeoutStartSec` there.

To go back, deploy the older version: its binary is still on the host. Remove old directories in `/opt/<service>` when you no longer need them.

A restart interrupts the service for as long as it takes to stop and start. And going back changes the binary, **not the database**: a version that migrated its schema leaves it migrated.

`make integration` tests all of this on a disposable host in Docker.

## Develop on a remote host

```sh
tug dev sync                                        # sync this worktree to dev:/workspace/wt/<slug>
tug dev run -- make check                           # sync and run in the matching subdirectory
tug dev run -pull app/build/outputs/apk/debug/app-debug.apk -- mise exec -- gradle :app:assembleDebug
tug dev sh                                          # open a shell in the remote worktree
tug dev ls                                          # list remote worktrees and active/stale status
tug dev gc -yes                                     # remove remote directories whose local worktree is gone
```

Each local checkout or worktree maps to its own remote directory (`<basename>-<hash>`), so parallel worktrees and agents never overwrite each other while sharing the host's build caches. `tug dev run` sets a per-worktree `COMPOSE_PROJECT_NAME`, throttles concurrent Gradle runs with `flock`, and can pull artifacts back with `-pull`.

Optional defaults can be set in `tug.toml`:

```toml
[dev]
host = "dev"              # or TUG_DEV_HOST / -host
dir = "/workspace/wt"     # or TUG_DEV_DIR / -dir
exclude = ["/extra/"]
```

## What it leaves to you

- **Releasing the dependents.** They get a commit, not a tag. Go picks the highest version that anything in a build requires, so an application gets the new version by requiring it itself.
- **Updating `go.work`.**
- **Images, web pages, and the configuration and secrets of hosts.** `tug deploy` handles the Go binary only.
- **Major versions from v2.** Their module path changes, and so do the imports. tug does not rewrite them.
