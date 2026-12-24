# sucrose – Design

Decisions agreed with the maintainer. Each one notes who decided and when, e.g.
"(maintainer, 2026-12-24)". Where this conflicts with the spec, this document wins.

## Architecture

- One statically linked Go binary (`sucrose`), `CGO_ENABLED=0`.
- Runs as a CGI program under **lighttpd** (`mod_cgi`). With no CGI environment it
  starts a plain HTTP server for local development, using the same `http.Handler`.
  Ctrl-C stops the dev server cleanly and closes the database.
- Storage: **one SQLite file** on the web server's local disk (`modernc.org/sqlite`).
- Templates, CSS, JS and SQL migrations are embedded into the binary (`embed`).
- UI: server-rendered HTML plus a small amount of plain JS (no framework).

### Configuration (environment, set via lighttpd `setenv.add-environment`)

| Variable | Meaning | Example |
|---|---|---|
| `SUCROSE_DB` | path to the SQLite file | `/var/lib/sucrose/sucrose.db` |
| `SUCROSE_ADMIN` | login name of the permanent administrator | `alice` |

### SQLite connection settings

- Every connection: `busy_timeout=5000`, `foreign_keys=ON`, transactions start with
  `BEGIN IMMEDIATE`.
- `journal_mode=WAL`, set once, retried briefly on SQLITE_BUSY.
- Migrations `internal/store/migrations/NNNN_*.sql`, tracked with `PRAGMA user_version`;
  a database newer than the binary is refused.

## Identity and permissions

- Identity: `REMOTE_USER` from lighttpd basic auth; empty → 401. Dev mode: `-user NAME`.
- TODO: who may create / edit / delete what; admin rights.

## Data model

TODO: tables, columns, constraints. Every change goes through the maintainer first.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| GET | `/` | main page |
| TODO | | |

## Operations

- Backup: `sucrose backup -db FILE [-keep N] DIR` (VACUUM INTO, dated file names).
- Set the edit password: `sucrose set-password -db FILE` (reads stdin), if the app has one.
- Logs: stderr goes to lighttpd's error log.
