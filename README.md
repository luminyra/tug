<img align="right" src="https://images.luminyra.dev/luminyra/github/tug/logo-v5.webp" alt="A teal tugboat with a red funnel." width="96" height="96">

# tug

tug releases Go modules that live in many repositories, and moves the modules that depend on them to the new version. It also puts the services among them on Linux hosts, as plain binaries, and runs them all on your own machine. It is one command without a configuration file, a database or a server: the dependencies come from the `go.mod` files, the versions from the git tags.

<p align="center"><img src="https://images.luminyra.dev/luminyra/github/tug/cover.webp" alt="A tugboat tows a barge carrying two wooden crates." width="640"></p>

## Install

```sh
make install
```

tug needs Go 1.27, git, make, and [gh](https://cli.github.com), signed in; to deploy, also ssh. Run it anywhere in the workspace: the directory with a `go.work` file whose direct children are the clones. It reads `origin/main` of each and never touches a working copy, so it works beside jj.

## See what needs attention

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

1. refuses unless everything is pushed, CI passed on `origin/main`, the changelog has the version, and the version is the next patch, minor or major one;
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
tug deploy quay v0.19.0 gw1         # print the plan
tug deploy quay v0.19.0 gw1 -yes    # carry it out
```

`gw1` is a host that `ssh gw1` reaches as root, or as a user whose `sudo` asks for no password. It needs systemd and an x86_64 or arm64 processor, but neither Go nor Docker. Put the configuration at `/etc/quay/quay.toml` first; environment variables may go to `/etc/quay/quay.env`. tug then

1. builds `cmd/quay` from the tag, on your machine, against the versions in its `go.mod`, not the ones in `go.work`;
2. uploads it to `/opt/quay/v0.19.0/quay`;
3. writes the unit `quay.service` next to it, with the arguments that the image has in that version, and the first time creates the user `quay`;
4. points `/opt/quay/current` to the version, which switches the binary and the unit together, and restarts the service;
5. brings the previous version back if the service does not tell systemd within 90 seconds that it is ready, or if it exits in the 5 seconds after that.

[srv](https://github.com/luminyra/srv) tells systemd once every startup step, such as migrations, is done. A service released with srv v0.9.0 or older does not, and tug refuses it.

Change the unit with `systemctl edit quay`, which every version keeps. A service whose migrations take long needs a higher `TimeoutStartSec` there.

To go back, deploy the older version: its binary is still on the host. Remove old directories in `/opt/quay` when you no longer need them.

A restart interrupts the service for as long as it takes to stop and start. And going back changes the binary, **not the database**: a version that migrated its schema leaves it migrated.

`make integration` tests all of this on a disposable host in Docker.

## Run everything on your machine

```sh
tug up              # all services
tug up bell till    # these, and ward
tug ps              # which run, and where they are reached
tug down            # stop them; the containers go on
```

`tug up` needs Docker with Compose, for PostgreSQL, Redis, NATS, SeaweedFS and Mailpit alone. The services run as plain binaries, on macOS and Linux. tug

1. starts the containers of the workspace's `compose.yaml`, and writes [that file](local/compose.yaml) if there is none;
2. builds the services from your working copies, uncommitted changes included, against the libraries that `go.work` lists;
3. starts ward, and makes an app named Demo in it the first time;
4. starts the others, and waits until each says that it is ready. For one that does not, it prints the end of its log.

Run it again after a change: it restarts the services whose binary or configuration changed, and leaves the others alone. They go on when the terminal closes, but do not come back by themselves after a crash or a reboot.

Everything is in `.tug` in the workspace: `.tug/<service>/<service>.toml`, `.tug/<service>/log`, and `.tug/secrets.json` with the secrets that tug made, ward's `admin_token` among them. tug writes a configuration once, from [`local/`](local), and keeps your edits; delete the file to get a new one. All ports are on the loopback interface. quay, the gateway, is at `http://<service>.localhost:18000`.

To start over, with empty databases: `tug down`, then `docker compose down -v`, and delete `.tug`.

The services do not know the Demo app yet: bell, till, mast, crate, murmur and lark refuse its users until an operator sets the app up there. atoll gives out no sandboxes until `atoll verify` has passed. This is for development: the passwords of the containers are public, and the services call each other without TLS.

## What it leaves to you

- **Releasing the dependents.** They get a commit, not a tag. Go picks the highest version that anything in a build requires, so an application gets the new version by requiring it itself.
- **Updating `go.work`.**
- **Images, web consoles, and the configuration and secrets of hosts.** `tug deploy` handles the Go binary only, and `tug up` starts no console.
- **Major versions from v2.** Their module path changes, and so do the imports. tug does not rewrite them.
