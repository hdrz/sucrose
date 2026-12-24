# AGENTS.md

Guidance for AI coding agents (and humans) working on this repository.
Read this file completely before making changes.

<!-- Starter kit from Milestones DB (2026-12). Fill in the
     TODO lines, then delete this comment. -->

## Project

**sucrose** – TODO: one sentence on what it does and for whom.
- Requirements: `docs/spec.*` (background, not the final word). Where it conflicts with
  `docs/design.md`, **the design wins**: it records the decisions agreed with the
  maintainer.
- Design: `docs/design.md`. Roadmap and progress: `.claude/tasks/`.
- Lessons carried over from an earlier project of the same kind: `docs/LESSONS.md`.
- A single static Go binary running as a **CGI program under lighttpd**, with a single
  **SQLite** file for storage. Few users. TODO: expected volume.

## The maintainer

The maintainer knows C and Object Pascal well and is **new to Go**. So:
- Write plain, explicit, boring Go. Prefer clarity to cleverness.
- Avoid generics, reflection, struct-tag magic, goroutines/channels, and deep interface
  hierarchies unless there is a concrete need. Explain the need when you add one.
- Add a short comment when using an idiom a C or Pascal programmer may not know
  (`defer`, `errors.Is`, `context`, closures over loop variables, `embed`).
- In PR descriptions and chat, briefly explain any new Go concept the change introduces.

How the maintainer likes to work (agreed on the earlier project):
- **Ask each PR's open questions before building it**, as a short numbered list with a
  suggested answer each; the maintainer often answers "1. ok, 2. yes, 3. …".
- After a feature is built, the maintainer tests it and sends review rounds; they go on
  the same branch until the maintainer says "merge".
- "**build so i can test**": build both release binaries (see Workflow) from the current
  branch, and note in `dist/BUILD.txt` that the branch is not merged.
- "**merge**": merge with `--no-ff`, delete the branch, record the merge in the roadmap,
  then push `main` (standing permission, see Limits).
- Replies in chat: short and plain; say what was done, what was not checked, and what
  the maintainer should look at.

## Hard constraints (never violate)

1. **Single static binary**: build with `CGO_ENABLED=0`. No cgo, no shared libraries, no
   runtime files: templates, static assets and migrations are embedded with `embed`.
2. **CGI model**: each request is a fresh process. No background goroutines that outlive
   the request, no in-memory caches or sessions. Process start-up plus a typical request
   must stay fast (target < 50 ms). Do no heavy work at start-up beyond opening the DB
   and checking migrations. (The dev server may use a goroutine for a clean shutdown.)
3. **One `http.Handler`** serves both CGI (`net/http/cgi`) and the local dev server.
   Never write code that only works in one mode.
4. **SQLite** via `modernc.org/sqlite` only. The DB file lives on local disk. Never
   suggest or configure a network filesystem path.
5. **Schema changes only through new numbered migrations** (`PRAGMA user_version`).
   Never edit a migration that has shipped; add a new one.
   *Until the first deployment* (the maintainer says when; recorded in
   `.claude/tasks/`), there is no data to keep: edit `0001_init.sql` directly and
   start from a fresh database instead of piling up migrations.
6. **Audit everything**: every create, update and delete writes an `audit_log` row
   **in the same transaction** as the change.
7. **No network access at runtime**: no CDNs, external fonts or analytics. Everything is
   embedded.
8. **UI is English only**. TODO: change if this app needs another language.

## Dependencies

Allowed without asking:
- Go standard library
- `modernc.org/sqlite` – database driver
- `golang.org/x/crypto/bcrypt` – password hashing
- TODO: add any others the maintainer approves (earlier project also used
  `golang.org/x/text/unicode/bidi`, `github.com/xuri/excelize/v2`, `github.com/go-pdf/fpdf`)

**Any other dependency (Go module or JS library) requires the maintainer's approval
first.** No web frameworks, ORMs, router libraries, CSS frameworks or JS frameworks.
Front-end code is plain HTML and CSS plus a small amount of plain JavaScript.

## Security rules

- Authentication is lighttpd basic auth: identity is `REMOTE_USER`. If it is empty,
  respond `401`; never fall back to a default user. The dev server takes the user from
  an explicit flag, never silently.
- Authorization is checked **on the server** for every state-changing request. A check
  that only happens in JS is not a check. TODO: the app's permission rule.
- State changes only on `POST`, with a same-origin check
  (`http.NewCrossOriginProtection`, Go 1.25+).
- SQL: **parameterized queries only**; never build SQL with string concatenation from input.
- HTML: render with `html/template` only; never `template.HTML` on user data.
- Uploads (if any): enforce size limits (`http.MaxBytesReader`), sniff the content type
  and accept only an allow-list; serve with the stored, verified MIME type and
  `X-Content-Type-Options: nosniff`.
- Passwords: bcrypt hashes only. Never log passwords or put them in URLs, errors or
  the audit log.
- Never commit secrets, real data or `.db` files.

## Code layout (target)

```
cmd/sucrose/         main: CGI vs dev-server switch, subcommands (backup, …)
internal/app/        HTTP handlers, routing, templates (embedded)
internal/store/      SQLite access, migrations (embedded), transactions
web/                 templates, CSS, JS (embedded into the binary)
deploy/              lighttpd sample config, cron example
docs/                spec, design, lessons
```
Keep `store` free of HTTP concerns, and keep `app` free of SQL.

## Workflow

- **TDD**: red, green, refactor, one behaviour at a time. Test behaviour through public
  APIs (`httptest` for handlers, a temporary SQLite file for the store, the real binary
  run as CGI / dev server in `cmd/` tests), not internals.
- **Before every commit**, in this order, all must pass:
  ```
  gofmt -l .            # must print nothing
  go vet ./...
  go test ./...
  CGO_ENABLED=0 go build ./cmd/sucrose
  node --check web/templates/app.js   # if there is page JS
  ```
- **Commits**: small and atomic: one behaviour, including its test and any docs it
  affects. Conventional-commit style messages explaining *why*. No "Generated by" or
  co-author footers.
- **Branches/PRs**: one roadmap item per branch (`feature/…`, `fix/…`); never commit
  straight to `main` once code work starts. Merge with `--no-ff`. Update
  `.claude/tasks/` and `docs/design.md` when a decision changes.
- **Release binaries**: always build **both**, from the same commit, into `dist/`
  (git-ignored), then update `dist/BUILD.txt` (one line per binary: commit, date,
  branch if not merged) and `dist/SHA256SUMS`:
  ```
  GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/sucrose-linux-amd64       ./cmd/sucrose
  GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/sucrose-windows-amd64.exe ./cmd/sucrose
  ```

## Limits: ask the maintainer first

Stop and ask before you:
- add a dependency, or change the language, driver or web server;
- change the data model beyond what `docs/design.md` describes, or change permissions;
- delete or rewrite existing migrations, tests or docs;
- touch anything outside this repository (system config, a real lighttpd setup, real DB
  files, the shell profile);
- push, open or merge PRs, or rewrite git history — **except**: after the maintainer
  says "merge", push `main` to origin without asking again;
- widen a task's scope beyond its roadmap item (note the idea in the task file instead).

When a requirement is ambiguous, ask instead of guessing. Record the answer in
`docs/design.md`.
