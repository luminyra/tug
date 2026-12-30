# The Luminyra platform on one machine

In the directory that has the clones of the repositories and `go.work`:

```sh
ln -s tug/examples/luminyra/tug.toml tug.toml
tug up
```

This starts PostgreSQL, Redis, NATS, SeaweedFS and Mailpit in Docker, and fourteen services as plain binaries. All ports are on the loopback interface; `tug ps` lists them. quay, the gateway, is at `http://<service>.localhost:18000`. ward's `admin_token` is in `.tug/secrets.json`, and mail arrives at http://127.0.0.1:8025.

`demo-app.sh` makes an app named Demo in ward. bell, till, crate, murmur and lark refuse its users until an operator sets the app up there, and atoll gives out no sandboxes until `atoll verify` has passed. deck, the console, is not started.

Beacon runs as a native binary at 127.0.0.1:18094 after Mast. On first setup the demo app gets a dedicated Mast publish key. To use real links, set the HTTPS origin and destinations in `.tug/beacon/beacon.toml`. For a pre-existing development PostgreSQL volume, add the missing beacon role and database using just the two beacon statements in compose.yaml. Existing generated Mast configs are preserved by tug. Add the Ward platform source from mast.toml to them to include new registrations.

To start over, with empty databases: `tug down`, `docker compose -f tug/examples/luminyra/compose.yaml down -v`, and delete `.tug`.

This is for development: the passwords of the containers are public, and the services call each other without TLS.

## SDK contracts and Go consumer checks

Run from the workspace root on a clean dev checkout.

```sh
tug dev run -- 'bash tug/examples/luminyra/sdk/check-contracts.sh'
tug dev run -- 'bash tug/examples/luminyra/sdk/check-go.sh'
```

The first script checks that the TypeScript, Swift and Kotlin clients of twelve
services are what the shared generator of `luminyra/.github` makes of their
contracts. Those are the protobuf definitions with the user RPC allowlist in
`sdk/contract/rpc.json`, or `sdk/contract/openapi.json`. Review user permissions before
adding a method to either.

The [Go consumer](sdk/testdata/consumer_test.go) loads all 16 services and their
operator clients in a temporary module with `GOWORK=off`. It replaces only the
local SDK modules, including the nested Weir meter module. It checks separate
Till operator and Fleet job credentials against a loopback HTTP fixture.

## Web SDK consumer checks

From the workspace root, run `tug dev run -- 'bash tug/examples/luminyra/sdk/check-web.sh'`.
The script packs the local SDKs, installs the tarballs into a temporary TypeScript project,
compiles the examples in strict mode and runs them with simulated network transports.

- [Chat](sdk/chat.mts) connects Ward login and token rotation to Pier and Lark, restores state, handles duplicate pushes and sends queued messages.
- [Checkout](sdk/checkout.mts) uses a Mast feature flag, interprets the Till payment action and tracks completion only after an authenticated status check.
- [OIDC](sdk/oidc.mts) checks Ward against the public oidc-client-ts integration.
- [Account](sdk/account.mts) reads Weir usage and budgets with a Ward session and loads the Parley media entry point.
- [Inbox](sdk/inbox.mts) binds Beacon attribution after consent and combines Bell unread events with Ward device registration.
- [Waiting](sdk/wait.mts) checks Atoll command resumption and Coffer approval status.
- [Feed](sdk/feed.mts) resumes a Crate upload with the separate transfer package, publishes a Murmur post and resolves media URLs.

These examples require no live credentials. They do not contact payment providers.

## Native SDK consumer checks

Run from the same workspace root with Swift 6.2 or Gradle and the Android SDK installed on the dev host.

```sh
tug dev run -- 'bash tug/examples/luminyra/sdk/check-native.sh swift'
tug dev run -- 'bash tug/examples/luminyra/sdk/check-native.sh android'
```

The SwiftPM consumer imports the 13 portable libraries in one executable. Parley's WebRTC target requires Apple tooling.
The Android consumer includes all 14 builds and assembles a debug APK. Both scripts use temporary projects and remove them on exit.
Device testing is still needed for StoreKit, platform credentials, push delivery and live audio/video.
