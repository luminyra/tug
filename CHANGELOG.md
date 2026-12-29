# Changelog

## [Unreleased]

## [0.5.0] - 2026-12-30

Released as `v0.5.0`.

- `tug release` accepts any canonical Go module version, including prereleases and versions that skip earlier numbers. Module checks no longer force the local Go toolchain, and readiness errors describe the required capability instead of a specific `srv` version.

## [0.4.0] - 2026-12-29

Released as `v0.4.0`.

- Deploy prebuilt executables by their full SHA-256 digest and verify the staged artifact before activation.

## [0.3.0] - 2026-12-28

Released as `v0.3.0`.

### Added

- `tug dev` syncs each worktree to its own directory on a remote host. Run commands in the matching subdirectory, open a shell, pull build artifacts and clean up stale worktrees. Set the host, base directory and extra exclusions in `[dev]` in `tug.toml`.
- The Luminyra example runs Beacon after Mast and provisions a dedicated publish key for the demo app. Mast also receives registration events from Ward.

## [0.2.0] - 2026-12-28

Released as `v0.2.0`.

### Added

- `tug ps -json` exports a read-only service snapshot for Deck without credentials, paths or command arguments.
- `tug.toml` describes the services of a project: where their main packages are, how they are started, and what they need on a developer's machine. tug now works in any repository or workspace, not only in one where the service `x` is `cmd/x` of the repository `x`.
- `tug up` builds the services of `tug.toml` from the working copy and runs them on this machine as plain binaries, with the containers they need. `tug down` stops them and `tug ps` lists them. `examples/luminyra` has the Luminyra platform.
- `tug deploy` takes a commit of `origin/main`, by default the latest, for services that are not released, and several services at once.

### Changed

- `tug deploy` builds with the `go.work` of the service's repository, if it has one.

## [0.1.0] - 2026-12-27

Released as `v0.1.0`.

### Added

- `tug status` lists dependencies that are behind, modules with unreleased changes, and repositories without CI.
- `tug release` checks and tags a version of a module, then requires it in the repositories that depend on it.
- `tug deploy` runs a released version of a service on a Linux host under systemd, and brings the previous version back if it does not get ready and stay up.
