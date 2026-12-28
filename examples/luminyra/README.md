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
