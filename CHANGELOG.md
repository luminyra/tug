# Changelog

## [Unreleased]

### Added

- `tug up` builds the services from their working copies and runs them on this machine as plain binaries, with the containers they need. `tug down` stops them and `tug ps` lists them.

## [0.1.0] - 2026-12-27

Released as `v0.1.0`.

### Added

- `tug status` lists dependencies that are behind, modules with unreleased changes, and repositories without CI.
- `tug release` checks and tags a version of a module, then requires it in the repositories that depend on it.
- `tug deploy` runs a released version of a service on a Linux host under systemd, and brings the previous version back if it does not get ready and stay up.
