# tug

tug releases Go modules that live in many repositories, and moves the modules that depend on them to the new version. It is one command without a configuration file, a database or a server: the dependencies come from the `go.mod` files, the versions from the git tags.

## Install

```sh
make install
```

tug needs Go 1.27, git, make, and [gh](https://cli.github.com), signed in. Run it anywhere in the workspace: the directory with a `go.work` file whose direct children are the clones. It reads `origin/main` of each and never touches a working copy, so it works beside jj.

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

A repository whose checks fail is not pushed. tug names it and keeps its checkout and log. One with uncommitted or unpushed work is skipped. Run the same command again to finish those: a version that is already released is not tagged again. So to catch up with a release of the past, name the latest version:

```sh
tug release resil v0.8.1 -yes
```

`-j` sets how many repositories are checked at once, 2 by default. Some checks start databases in Docker.

## What it leaves to you

- **Releasing the dependents.** They get a commit, not a tag. Go picks the highest version that anything in a build requires, so an application gets the new version by requiring it itself.
- **Updating `go.work`, images and deployments.**
- **Major versions from v2.** Their module path changes, and so do the imports. tug does not rewrite them.
