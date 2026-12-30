# AGENTS.md

Guidance for AI coding agents (and humans) working on this repository.
Read this file completely before making changes.

## Project

**sucrose** – a small, Nightscout-compatible server for one person's diabetes data. It
receives glucose, insulin, carbs and device status from the producer (AAPS on the
phone), serves them to followers (AAPS in follower mode, xDrip+ in Nightscout-follower
mode), and shows graphs and trends on a web page.
- Design: `docs/design.md` (decisions agreed with the maintainer; it wins over anything
  else). Roadmap and progress: `.claude/tasks/` (kept out of the repository, like `private/`, which holds the maintainer's own deploy guide).
- The API contract sucrose implements: `docs/nightscout-api-v3.md`. How a follower phone
  sends commands to the master, and pairing (PIN, QR code): `docs/client-control.md`.
  What supporting Nightscout's alarms would mean (not built yet): `docs/alarms.md`.
- A single static Go binary, `sucrose serve`, running as a systemd service **behind
  Caddy** (HTTPS + reverse proxy), with a single **SQLite** file for storage.
  One person's data, a handful of clients. Volume: about 700 documents a day.

## The maintainer

The maintainer knows C and Object Pascal well and is **new to Go**. So:
- Write plain, explicit, boring Go. Prefer clarity to cleverness.
- Avoid generics, reflection, struct-tag magic, goroutines/channels, and deep interface
  hierarchies unless there is a concrete need. Explain the need when you add one.
- Add a short comment when using an idiom a C or Pascal programmer may not know
  (`defer`, `errors.Is`, `context`, closures over loop variables, `embed`, goroutines,
  mutexes).
- In PR descriptions and chat, briefly explain any new Go concept the change introduces.

How the maintainer likes to work (agreed on the earlier project):
- **Ask each PR's open questions before building it**, as a short numbered list with a
  suggested answer each; the maintainer often answers "1. ok, 2. yes, 3. …".
- After a feature is built, the maintainer tests it and sends review rounds; they go on
  the same branch until the maintainer says "merge".
- The maintainer never builds: **after every change, rebuild the local app**
  `./sucrose` in the repo root (git-ignored) and give the run command, not a build
  command.
- Release binaries in `dist/` **only on request** ("build release", "build dist", …):
  build the Linux binary (see Workflow) from the current branch, and note in `dist/BUILD.txt` when
  the branch is not merged.
- "**merge**": merge with `--no-ff`, delete the branch, record the merge in the roadmap,
  then push `main` (standing permission, see Limits).
- Replies in chat: short and plain; say what was done, what was not checked, and what
  the maintainer should look at.

## Hard constraints (never violate)

1. **Single static binary**: build with `CGO_ENABLED=0`. No cgo, no shared libraries, no
   runtime files: templates, static assets and migrations are embedded with `embed`.
2. **One long-running process** (`sucrose serve`) behind Caddy. In production it
   listens on a **Unix socket** (`/run/sucrose/sucrose.sock`), in development on a
   loopback TCP address (`127.0.0.1:PORT`); never on a public address. Caddy does TLS. It shuts down cleanly
   on SIGTERM / Ctrl-C (stop accepting, close sockets, close the DB). The dev server is
   the same command.
3. **One `http.Handler`** serves the API, the websocket push channel and the web pages.
   Goroutines exist only where the server needs them: `net/http` runs each request in
   its own goroutine, and the push hub runs one reader and one writer per socket. Shared
   state (the push hub's subscriber list, the login cache) is guarded by a mutex. No other background
   goroutines.
4. **SQLite** via `modernc.org/sqlite` only. The DB file lives on local disk. Never
   suggest or configure a network filesystem path.
5. **Schema changes only through new numbered migrations** (`PRAGMA user_version`).
   Never edit a migration that has shipped; add a new one.
   *Until the first deployment* (the maintainer says when; recorded in
   `.claude/tasks/`), there is no data to keep: edit `0001_init.sql` directly and
   start from a fresh database instead of piling up migrations.
6. **Audit changes**: every update, patch and delete (all collections, from any client)
   and every admin action (users, subjects, secrets) writes an `audit_log` row with
   before/after JSON **in the same transaction** as the change. Creates are not
   audited: the document's own `srvCreated` and `subject` record when and who.
7. **No outgoing network calls**: sucrose only answers requests. No CDNs, external fonts
   or analytics. Everything the web page needs is embedded.
8. **Client compatibility first**: the API must behave like Nightscout's for the calls
   AAPS and xDrip+ make (`docs/nightscout-api-v3.md`). When unsure how Nightscout
   behaves, check its source; do not guess.
9. **UI is English only**.

## Dependencies

Allowed without asking:
- Go standard library
- `modernc.org/sqlite` – database driver
- `golang.org/x/crypto/bcrypt` – password hashing
- `github.com/coder/websocket` – push channel (approved 2026-12-28, PR 9)

- uPlot 1.6.32 – plots on the web page, embedded in `web/static/` (approved
  2026-12-28, PR 10)

**Any other dependency (Go module or JS library) requires the maintainer's approval
first**, and its license must allow use in an AGPL-3.0-or-later program (sucrose's
license, as Nightscout's and AAPS's; `LICENSE`). No web frameworks, ORMs, router libraries, CSS frameworks or JS frameworks.
Front-end code is plain HTML and CSS plus a small amount of plain JavaScript.

## Security rules

- **API clients** (AAPS, xDrip+) authenticate with:
  - a JWT from `/api/v2/authorization/request/<accessToken>` sent as
    `Authorization: Bearer` (API v3), or the access token in the socket `subscribe`;
  - the `api-secret` header (SHA-1 hex of the API secret) for the read-only v1 subset.
  Missing or bad credentials → `401`; valid but without permission → `403`.
- **Web pages** use sucrose's own basic auth (users table, bcrypt). No default user.
- Authorization is checked **on the server** for every request, per collection and
  operation (`api:<collection>:<read|create|update|delete|admin>`).
- Web-page state changes only on `POST`, with a same-origin check
  (`http.NewCrossOriginProtection`, Go 1.25+).
- SQL: **parameterized queries only**; never build SQL with string concatenation from
  input. JSON paths in filters are validated (`[A-Za-z0-9_.]`) and passed as parameters.
- HTML: render with `html/template` only; never `template.HTML` on user data. Stored
  documents are untrusted input.
- Limit request body sizes (`http.MaxBytesReader`).
- Secrets: bcrypt for passwords; access tokens, the JWT key and the API secret hash
  live in SQLite. Never log them or put them in error messages or the audit log.
  Secrets are set from the shell by reading **stdin**, never argv.
- Never commit secrets, real data or `.db` files.

## Code layout (target)

```
cmd/sucrose/         main: serve, webuser, apiuser, set-secret, backup, prune; help texts in help.go
internal/app/        web pages, templates (embedded)
internal/nsapi/      /api/v3, /api/v2/authorization/request, /api/v1 subset
internal/nsdoc/      Nightscout document rules: identifier, dates, validation (no HTTP, no SQL)
internal/push/       push hub + Socket.IO v4 server (/storage)
internal/stats/      Statistics page figures, AGP profile, events (no HTTP, no SQL)
internal/profile/    Admin page: AAPS profile and profile switches (no HTTP, no SQL)
internal/guard/      client address, failed-login delay, robots/HSTS headers
internal/auth/       users, subjects, permissions, JWT, api-secret
internal/store/      SQLite access, migrations (embedded), transactions, audit
web/                 templates, CSS, JS (embedded into the binary)
deploy/              Caddyfile and systemd samples
docs/                design, API contract, tokens and secrets, client control, alarms
```
Keep `store` free of HTTP concerns, and keep `app`, `nsapi` and `push` free of SQL.

## Workflow

- **TDD**: red, green, refactor, one behaviour at a time. Test behaviour through public
  APIs (`httptest` for handlers, a temporary SQLite file for the store, the real binary
  started as `serve` in `cmd/` tests), not internals.
- **Before every commit**, in this order, all must pass:
  ```
  gofmt -l .            # must print nothing
  go vet ./...
  go test ./...
  CGO_ENABLED=0 go build ./cmd/sucrose
  node --check web/static/sucrose.js web/static/admin.js && node --test web/js_test.mjs   # page JS
  ```
- **Commits**: small and atomic: one behaviour, including its test and any docs it
  affects. Conventional-commit style messages explaining *why*. No "Generated by" or
  co-author footers.
- **Branches/PRs**: one roadmap item per branch (`feature/…`, `fix/…`); never commit
  straight to `main` once code work starts. Merge with `--no-ff`. Update
  `.claude/tasks/` and `docs/design.md` when a decision changes.
- **Local app** (after every change): `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o sucrose ./cmd/sucrose`
  (`-s -w` drops the debugger tables: 20 MB → 14 MB; stack traces still work).
- **Before each release**: `go run golang.org/x/vuln/cmd/govulncheck@latest ./...`. If
  vuln.go.dev is unreachable (as in this container), check each module of
  `go list -deps -f '{{with .Module}}{{.Path}} {{.Version}}{{end}}' ./cmd/sucrose`
  against GitHub's advisory database and make sure the Go toolchain is the newest
  patch release.
- **Release binary** (on request only): sucrose runs only on a Linux host (maintainer,
  2026-12-29), so build only Linux amd64, into `dist/` (git-ignored), then update
  `dist/BUILD.txt` (commit, date, branch if not merged) and `dist/SHA256SUMS`:
  ```
  GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/sucrose-linux-amd64 ./cmd/sucrose
  ```

## Limits: ask the maintainer first

Stop and ask before you:
- add a dependency, or change the language, driver or web server;
- change the data model beyond what `docs/design.md` describes, or change permissions;
- delete or rewrite existing migrations, tests or docs;
- touch anything outside this repository (system config, a real Caddy or systemd
  setup, real DB files, the shell profile);
- push, open or merge PRs, or rewrite git history — **except**: after the maintainer
  says "merge", push `main` to origin without asking again;
- widen a task's scope beyond its roadmap item (note the idea in the task file instead).

When a requirement is ambiguous, ask instead of guessing. Record the answer in
`docs/design.md`.
