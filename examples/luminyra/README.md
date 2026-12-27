# The Luminyra platform on one machine

In the directory that has the clones of the repositories and `go.work`:

```sh
ln -s tug/examples/luminyra/tug.toml tug.toml
tug up
```

This starts PostgreSQL, Redis, NATS, SeaweedFS and Mailpit in Docker, and thirteen services as plain binaries. All ports are on the loopback interface; `tug ps` lists them. quay, the gateway, is at `http://<service>.localhost:18000`. ward's `admin_token` is in `.tug/secrets.json`, and mail arrives at http://127.0.0.1:8025.

`demo-app.sh` makes an app named Demo in ward. bell, till, mast, crate, murmur and lark refuse its users until an operator sets the app up there, and atoll gives out no sandboxes until `atoll verify` has passed. deck, the console, is not started.

To start over, with empty databases: `tug down`, `docker compose -f tug/examples/luminyra/compose.yaml down -v`, and delete `.tug`.

This is for development: the passwords of the containers are public, and the services call each other without TLS.
