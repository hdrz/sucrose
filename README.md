# sucrose

A small, fast Nightscout-compatible server for one person's diabetes data: AAPS
uploads to it, AAPS and xDrip+ followers read from it, and a web page shows graphs.
One static Go binary and one SQLite file. Design: [docs/design.md](docs/design.md).

Status: early development (web users and database; no API yet).

## Build (developers)

Needs Go 1.26 or newer.

```
go test ./...
CGO_ENABLED=0 go build ./cmd/sucrose
```

## Run (development)

```
./sucrose serve -db dev.db -addr 127.0.0.1:8080 -dev-user alice
```

Open http://127.0.0.1:8080/. `-dev-user` treats every request as logged in as that
user; it is for development only. Ctrl-C stops the server cleanly. To try the real
login instead, add a user and leave out `-dev-user`:

```
./sucrose user add -db dev.db alice        # type the password, then Enter
./sucrose serve -db dev.db -addr 127.0.0.1:8080
```

## Users

| Command | Effect |
|---|---|
| `sucrose user add -db FILE NAME` | add a user, or change its password; password from stdin, at least 6 characters |
| `sucrose user delete -db FILE NAME` | remove a user; a running server notices at once |

## Phones and followers (API subjects)

AAPS and xDrip+ log in with an access token. Give each device its own subject:

| Command | Effect |
|---|---|
| `sucrose subject add -db FILE NAME uploader` | the master phone (AAPS uploading): may do everything |
| `sucrose subject add -db FILE NAME follower` | AAPS or xDrip+ following: reads everything, uses client control |
| `sucrose subject list -db FILE` | names and roles |
| `sucrose subject token -db FILE NAME` | a new token for a lost or leaked one; the old one stops working |
| `sucrose subject delete -db FILE NAME` | remove a device; it is locked out at once |

`add` and `token` print the access token (`name-0123456789abcdef`) **once**; sucrose
keeps only a hash of it. Enter it in AAPS (NSClient v3: URL and access token).

## Run (production)

sucrose runs as a systemd service behind Caddy and listens on a Unix socket:

```
sucrose serve -db /var/lib/sucrose/sucrose.db -addr unix:/run/sucrose/sucrose.sock
```

See `deploy/sucrose.service` and `deploy/Caddyfile` (both untested so far).
