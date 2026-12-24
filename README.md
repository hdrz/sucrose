# sucrose

A small, fast Nightscout-compatible server for one person's diabetes data: AAPS
uploads to it, AAPS and xDrip+ followers read from it, and a web page shows graphs.
One static Go binary and one SQLite file. Design: [docs/design.md](docs/design.md).

Status: early development (skeleton only).

## Build (developers)

Needs Go 1.25 or newer.

```
go test ./...
CGO_ENABLED=0 go build ./cmd/sucrose
```

## Run (development)

```
./sucrose serve -addr 127.0.0.1:8080 -dev-user alice
```

Open http://127.0.0.1:8080/. `-dev-user` treats every request as logged in as that
user; it is for development only. Ctrl-C stops the server cleanly.

## Run (production)

sucrose runs as a systemd service behind Caddy and listens on a Unix socket:

```
sucrose serve -addr unix:/run/sucrose/sucrose.sock
```

See `deploy/sucrose.service` and `deploy/Caddyfile` (both untested so far).
