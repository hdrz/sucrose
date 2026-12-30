# sucrose – Design

Decisions agreed with the maintainer. Each one notes who decided and when, e.g.
"(maintainer, 2026-12-24)". This document wins over everything else.

## Purpose

sucrose **replaces a Nightscout server** for one person's data (maintainer, 2026-12-24):
- **receives** data from the producer: AAPS on the phone (NSClient v3, `/api/v3`);
- **serves** it to consumers: AAPS in follower mode (`/api/v3` + websocket push,
  including AAPS *client control*) and xDrip+ in Nightscout-follower mode (read-only
  `/api/v1` subset);
- **shows** graphs and trends on a web page.

The client contract (which calls AAPS and xDrip+ make, verified in their source) is in
`docs/nightscout-api-v3.md`.

## Architecture

```
AAPS master ──REST v3 + socket──┐
AAPS follower ──REST v3 + socket┤
xDrip+ follower ──REST v1 poll──┼──HTTPS──▶ Caddy ──HTTP/WS unix socket──▶ sucrose serve ──▶ SQLite
browser ──web login─────────────┘                                          │
                                         write committed ──▶ push hub ──▶ subscribed sockets
```

- Language: **Go**, one statically linked binary, `CGO_ENABLED=0` (maintainer,
  2026-12-24; Rust, Free Pascal and C considered).
- **Long-running `sucrose serve`** under systemd, **behind Caddy** (maintainer,
  2026-12-24). Caddy does HTTPS and proxies everything, websockets included, to sucrose
  over a **Unix socket** (maintainer, 2026-12-24): the server also hosts other Caddy
  sites, and a socket can't clash with any port, is only reachable by the `caddy` group,
  and is slightly faster than loopback TCP. No CGI mode: CGI cannot hold the websockets that AAPS client control
  needs.
- sucrose runs at the **root of its own host name** (e.g. `https://sucrose.example.org/`),
  because xDrip+ uses absolute paths (`/api/v1/…`) and ignores any base path.
- Storage: **one SQLite file** on local disk (`modernc.org/sqlite`).
- Templates, CSS, JS and SQL migrations are embedded into the binary (`embed`).
- Clean shutdown on SIGTERM / Ctrl-C: stop accepting, close sockets, close the DB.
- `-addr unix:PATH`: remove a stale socket file at start, create the socket with mode
  0660 (group = the service's group; the `caddy` user is a member), remove it on exit.
  Any other `-addr` must be a loopback TCP address.

### Command line

| Command | Purpose |
|---|---|
| `sucrose serve -addr unix:/run/sucrose/sucrose.sock -db FILE` | run the server (production) |
| `sucrose serve -addr 127.0.0.1:8080 -db FILE` | run the dev server (TCP, loopback) |
| `sucrose webuser add -db FILE NAME` | add a web-page user or change its password; password from stdin |
| `sucrose webuser delete -db FILE NAME` | remove a web-page user |
| `sucrose apiuser add -db FILE NAME ROLE` | add an API user (`uploader` or `follower`); prints its access token once |
| `sucrose apiuser list -db FILE` | names and roles (never tokens) |
| `sucrose apiuser token -db FILE NAME` | new access token for an API user; the old one stops working |
| `sucrose apiuser delete -db FILE NAME` | remove an API user; its JWTs stop working at once |
| `sucrose set-secret -db FILE` | set the v1 API secret (for xDrip+); read from stdin |
| `sucrose backup -db FILE [-keep N] DIR` | `VACUUM INTO` a dated copy |

`webuser` and `apiuser` are the names the help shows (maintainer, 2026-12-29); `user` and
`subject` (Nightscout's word for an API user) still work as aliases, and messages use the
word that was typed. Inside sucrose (table, audit actions, the documents' `subject` field)
the old names stay.

## Push (Socket.IO, maintainer 2026-12-28)

- A Socket.IO v4 server (Engine.IO 4 only; the older v3 protocol is refused), written
  in sucrose (`internal/push`) at `/socket.io/`, namespace **`/storage`**. AAPS
  (Java socket.io-client 2.1.2) connects by HTTP long-polling first, then upgrades to
  a websocket (`github.com/coder/websocket`); both transports are supported.
- `subscribe` (with ack) carries `accessToken` (the access token, not a JWT) and
  `collections`; unknown names are ignored; each collection needs `api:<col>:read`,
  `settings` needs `api:settings:admin`. Answers as Nightscout:
  `{success:true, collections}` or `{success:false, message}`.
- After a write commits, sockets subscribed to that collection get `create`
  (`{colName, doc}`) for a new document, `update` (`{colName, doc}`) for a replace
  (POST dedup, PUT) or PATCH (the merged document), `delete` (`{colName,
  identifier}`) for a normal or permanent delete.
- Before each push the subject is re-checked; a deleted subject or replaced token
  closes the socket.
- Limits: ping every 25 s, pong timeout 20 s, at most 20 sockets, messages ≤ 1 MB, a
  socket not subscribed within 30 s is closed. Dead polling sessions are swept on the
  next request (no timer goroutine); a websocket has one reader and one writer
  goroutine.
- Order: one Publish at a time, so followers get changes in the order they were
  published. Two requests changing the same document at the same moment can still
  publish in the opposite order of their commits (pushing from inside the write
  transaction would close that gap); AAPS catches up through HISTORY after any
  reconnect. Noted, not fixed (review, 2026-12-28).
- `/alarm` (server-side alarms) later; until then a namespace error.
- Client control: PIN pairing (the follower's token from `sucrose apiuser add …
  follower`). AAPS's QR set-up (needs `/api/v2/authorization/roles|subjects`) later;
  those calls answer `404`.
- While the socket is up, AAPS stops polling and gets changes at once; client control
  (signed envelopes in `settings`, round trip within about 8 s) works only this way.

## Identity and permissions

Plain explanation of tokens, JWTs and secrets: `docs/tokens-and-secrets.md`.


- **API subjects** (AAPS phones, xDrip+). Decisions (maintainer, 2026-12-27):
  - Two built-in roles, no custom permissions for now:
    `uploader` = `*` (the master phone: everything, `settings` included, for client
    control); `follower` = `api:*:read` + `api:settings:*` (reads everything and uses
    the client-control mailbox in `settings`). One role per subject.
  - Permissions are Shiro-style `api:<collection>:<read|create|update|delete|admin>`,
    matched part by part; `*` matches any part, and a shorter permission covers
    everything below it (`*` covers all).
  - Access token `<prefix>-<16 hex>` as in Nightscout (prefix = the name in lower case,
    at most 10 characters; the hex part is random). Only its SHA-256 is stored; the
    token is printed once by `apiuser add` / `apiuser token`. A stolen DB copy holds no
    working token.
  - `apiuser add`, `token` and `delete` write audit rows (name and role, never the token
    or its hash).
- **JWT**: `GET /api/v2/authorization/request/<accessToken>` returns
  `{token, sub, permissionGroups, iat, exp}`; the HS256 JWT carries `accessToken`, `iat`,
  `exp` (8 h), as in Nightscout. The signing key (32 random bytes) is generated by the
  first `serve` and stored in `keys`. Every API request looks the subject up again, so a
  deleted subject or a replaced token is refused at once (`401`), not after up to 8 h.
  (Nightscout answers `403` there; AAPS refreshes on both and then reports "invalid
  token".)
- **Permission check**: `GET /api/v2/authorization/debug/check/<permission>` answers
  `{"check":true}`, or `401` when the JWT lacks it. AAPS asks it for
  `api:settings:create|update` whenever `/api/v3/status` does not show full rights.
- Failed logins are not delayed or blocked yet (Nightscout delays by IP); that needs
  `X-Forwarded-For` from Caddy. Revisit in PR 12 (ops).
- **v1 secret**: xDrip+ sends `api-secret: <sha1 hex>`; only that hash is stored. Grants
  read access to the v1 subset only.
  `set-secret` refuses a secret under 12 characters and warns below 60 bits of entropy,
  as Nightscout does for `API_SECRET` (maintainer, 2026-12-27).
- **Web pages**: sucrose's own basic auth, `users` table with bcrypt hashes. Read-only
  pages to start with. Decisions (maintainer, 2026-12-24):
  - `sucrose webuser add -db FILE NAME` reads the password from stdin; run again for an
    existing name to change the password. `sucrose webuser delete -db FILE NAME`.
    Both are audited.
  - Passwords: at least 10 characters, a warning below 60 bits (maintainer,
    2026-12-28, PR 13; 6 while developing before that). Wrong ones delay the address
    (see "Hardening").
  - bcrypt costs ~50–80 ms per check and basic auth sends the password on every
    request, so verified logins are cached in memory for 10 minutes. Each request still
    reads the user's stored hash (cheap); the cache key is SHA-256 of name + password +
    stored hash (never the password itself), so a password change or deletion by the
    CLI (a separate process) takes effect on the next request.
  - `-dev-user NAME` stays, for development only.

## v3 create and read (maintainer, 2026-12-27)

- CREATE and READ for all six collections in one code path; a POST matching a stored
  identifier replaces it (`200`, `isDeduplication`) and is audited as an update with
  before/after JSON. Collection specifics (settings, profile, food) in PR 7.
- Identifiers copied exactly from Nightscout (quirks included); dedup by identifier
  only.
- `srvModified` is computed inside the write transaction as
  `max(now, highest stored + 1)`: no in-memory state, safe across restarts and a clock
  set back.
- Documents are stored as received (no HTML stripping; may change after deployment).
  Date normalisation and validation as Nightscout. JSON only. One object per POST,
  body at most 1 MB.

## v3 search (maintainer, 2026-12-28)

- Filters behave as in Nightscout (MongoDB): a number matches only numbers, text only
  text, `true`/`false` only booleans; `ne` and `nin` also match documents without the
  field, the other operators do not. `in`/`nin` values are always text, as in
  Nightscout (so `sgv$in=100|120` finds nothing when `sgv` is a number).
- `re` uses Go's regular expression syntax (no lookahead, no backreferences); a
  broken pattern is `400 Bad filter regex` (Nightscout: `500`).
- Field names in filters, `sort` and `fields` must be `[A-Za-z0-9_]` parts joined by
  dots; anything else is `400 Bad field name` (Nightscout accepts any name). Dots
  reach into nested objects, not into arrays.
- `filter_parameters` (newer Nightscout, unused by AAPS and xDrip+) is not supported:
  `400`.
- Sort order across types as MongoDB (missing/null, numbers, text, objects, arrays,
  booleans); ties broken by identifier, created_at, date (same direction), then
  storage order, so `skip` paging is stable.
- Settings search needs `api:settings:admin` (both roles have it). `fields=a,b`
  returns only those fields (identifier too only when listed). `limit` 1–1000
  (default 1000), `skip` ≥ 0; no setting. Deleted documents are never returned.

## v3 history, update and delete (maintainer, 2026-12-28)

- PUT, PATCH, DELETE and HISTORY for all six collections in one code path, as
  Nightscout. `/api/v3/lastModified` per readable collection: the later of the newest
  `srvModified` and the newest `date` (entries) or `created_at` (others), deleted
  documents included.
- DELETE keeps the document (`isValid:false`, new `srvModified`, `modifiedBy`), so
  HISTORY shows it; deleting again answers `200` and bumps `srvModified`.
  `?permanent=true` removes the row (followers only learn it through the socket,
  PR 9). Deleted documents are kept until the retention work (PR 12).
- PATCH sets top-level fields (a nested object is replaced whole, `null` is stored),
  no date normalisation, immutable fields must match, `modifiedBy` = caller.
  PUT inserts (`201`, needs create) or replaces (`200`, needs update; keeps
  `srvCreated`, sets `subject`); the URL identifier wins. Both: `410` on a deleted
  document, `412` when `If-Unmodified-Since` is older than the stored change (whole
  seconds). No treatment-duration normalisation (as PR 4).
- HISTORY `/history/<time>` (after it) or `/history` with a `Last-Modified` header (at
  or after, whole seconds), oldest change first, deleted documents included, limit
  1000, `fields`; `ETag W/"<ms>"` and `Last-Modified` of the newest change. Settings
  needs admin. A bad header is `400` (Nightscout returns an empty list).
- Audit actions: `doc.update` (PUT replace), `doc.patch`, `doc.delete`, `doc.purge`
  (permanent; before only); a PUT that inserts is a create, not audited.

## AAPS compatibility check (maintainer, 2026-12-28)

- PR 7 adds no endpoints: Nightscout's v3 collections share one code path, and the
  only per-collection rules (fallback date fields, settings needs admin) are built.
  Instead a replay test sends AAPS-shaped documents of every collection and treatment
  type through what AAPS does, and sucrose's answers are checked against AAPS's own
  contract tests (differences go to the maintainer).
- Test data is our own, modeled on AAPS's upload code; no AAPS files are copied.
- Licence: not chosen yet; it should follow Nightscout and AAPS (both AGPL-3.0).
  Decide before the code is published.
- AAPS's QR set-up of follower phones creates tokens through
  `/api/v2/authorization/roles|subjects` and reads them back, which hash-only token
  storage cannot do. Decided in PR 9 after reading AAPS's pairing code; until then
  those calls answer `404`.

## v1 read subset for xDrip+ (maintainer, 2026-12-28)

- `GET /api/v1/entries`, `/api/v1/treatments`, `/api/v1/devicestatus` (also `.json`);
  no writes, nothing else.
- Query: `count`, `find[date][$gt|$gte|$lt|$lte]` (`find[created_at]…` for treatments
  and devicestatus), `find[type]`; `rr` ignored; any other `find[…]` → `400`.
- As Nightscout: newest first, deleted documents left out, `count` default 10
  (treatments 100, or 1000 with a `find`), only the last 4 days without a date
  filter. `count` is capped at 10000.
- Each document as stored plus `_id` = its identifier (xDrip+ needs `_id`). JSON only;
  entries get `Last-Modified` of the newest entry; no `304`.
- `api-secret` header (SHA-1 hex, exact match, any case) is either the SHA-1 of a
  subject's access token (that subject's permissions; `subjects.token_sha1`) or the
  SHA-1 of the v1 secret (read on the v1 endpoints only, not admin as in Nightscout).
  No header or no match → `401`; a subject without read → `403`. The README
  recommends a follower token for xDrip+.
- `sucrose set-secret -db FILE` reads the secret from stdin (≥ 12 characters, warning
  below 60 bits as Nightscout), stores only its SHA-1 (`keys`), audited;
  `sucrose clear-secret -db FILE` removes it.

## Hardening (maintainer, 2026-12-28, PR 13)

Compared with Nightscout first (it is readable by everyone by default, CSP off, and its
failed-login delay sleeps each request and needs `TRUST_PROXY` set by hand).

- **Client address**: on the Unix socket (only Caddy can reach it) the last entry of
  `X-Forwarded-For`; on TCP (development) the connection's address. IPv6 grouped by
  /64. The same rule decides whether `X-Forwarded-Proto` is believed.
- **Failed authentication delay** (review round 1, 2026-12-28). One delay list, with
  keys that keep apart the web login (per address) and API/socket credentials (per
  address and the subject a token names; `api-secret` has no name). A guess with a
  token can only ever match the subject whose name it starts with, so a phone at home
  with a stale token delays only guesses at its own subject, never the uploader or
  the browser. After each wrong credential the key waits 1, 2, 4 … s, at most 5 min;
  meanwhile the API answers **429** with `Retry-After` and the web login answers
  **401 with the login dialog** and the same text (the server never sleeps). Only one
  attempt per key is checked at a time, so guesses sent in parallel do not slip
  through. A success does **not** reset the count (one valid credential could
  otherwise reset it between guesses); a key is forgotten 30 minutes after its last
  failure. A full table (10000 keys) drops the least punished entry.
- **Never delayed and never counted**: a JWT with our own signature (valid or
  expired, also when renewing with it, or when its subject was deleted), because
  nobody can guess one, and AAPS sends one with every upload; a web login still in
  the login cache (verified within 10 minutes); a missing credential; AAPS's plain
  "Bearer". On the Unix socket a request without `X-Forwarded-For` gets the key
  "local", logged once (Caddy must set the header).
- Each failure is logged (time, address, user name or what was tried; never a
  secret) to standard error, i.e. the systemd journal.
- Web passwords: at least **10** characters, a warning below 60 bits (as the v1
  secret). Existing passwords keep working.
- `robots.txt` (`Disallow: /`, no login) and `X-Robots-Tag: noindex, nofollow` on
  every answer; `Strict-Transport-Security: max-age=31536000` on answers that came over
  HTTPS through Caddy.
- Server: headers within 10 s, at most 16 KB of them; idle connections closed after
  2 min; no write timeout (long-polls, websockets). No general rate limit (AAPS
  uploads in bursts); Caddy can add one. No Fossil-style robot defences (nothing is
  public).
- `govulncheck` over the module now and before each release. 2026-12-28: vuln.go.dev
  is blocked from the development container, so each module of the binary was
  checked against GitHub's advisory database instead: no known vulnerabilities
  (x/crypto v0.62.0 is past every fix, the newest in v0.52.0); Go 1.27.5 is the newest
  patch release.
- A replaced token used once more counts against that subject only, so a phone set up
  again right after `apiuser token` may have to wait a moment.

## Data model

Documents are **stored whole as JSON** (maintainer, 2026-12-24): clients send many
fields that vary by event type and by app version, and they expect them back unchanged,
so there is no column per JSON field. Fields that are searched, sorted or deduplicated on
are copied into columns in the same statement.

```sql
CREATE TABLE docs (
  id           INTEGER PRIMARY KEY,
  collection   TEXT    NOT NULL,  -- entries, treatments, devicestatus, profile, food, settings
  identifier   TEXT    NOT NULL,  -- v3 identifier
  date         INTEGER,           -- event time, epoch ms
  created_at   TEXT,              -- ISO 8601 copy of date
  srv_created  INTEGER NOT NULL,  -- server insert time, epoch ms
  srv_modified INTEGER NOT NULL,  -- server last-change time, epoch ms (HISTORY, push)
  is_valid     INTEGER NOT NULL DEFAULT 1,  -- 0 = soft-deleted
  type         TEXT,              -- entries: sgv / mbg / cal
  event_type   TEXT,              -- treatments: Meal Bolus, Temp Basal, …
  doc          TEXT    NOT NULL,  -- the complete JSON document (source of truth)
  UNIQUE (collection, identifier)
);
CREATE INDEX docs_date     ON docs (collection, date);
CREATE INDEX docs_modified ON docs (collection, srv_modified);
CREATE INDEX docs_created  ON docs (collection, created_at);
-- for graphs, computed from the JSON, not stored twice:
-- sgv, insulin, carbs  REAL GENERATED ALWAYS AS (json_extract(doc, '$.<field>')) VIRTUAL
```

Other tables (ordinary columns): `users (name, password_hash)`,
`subjects (name, token_hash, token_sha1, roles)`, `keys (name, value)` (JWT key, v1 secret hash),
`audit_log (at, who, action, collection, identifier, before_json, after_json)`,
`config (name, value)` (settings such as the ranges, JSON).

- Rare filters use `json_extract(doc, ?)`; the field name is validated
  (`[A-Za-z0-9_.]`) and passed as a parameter.
- Expected size: entries ~35 MB/year, treatments ~35 MB/year, devicestatus ~2–3 MB/day.
- Retention: see "Operations" (device status 30 days, entries and treatments kept
  unless `-days` is given).

### SQLite connection settings

- Every connection: `busy_timeout=5000`, `foreign_keys=ON`, transactions start with
  `BEGIN IMMEDIATE`.
- `journal_mode=WAL`, set once, retried briefly on SQLITE_BUSY.
- Migrations `internal/store/migrations/NNNN_*.sql`, tracked with `PRAGMA user_version`;
  a database newer than the binary is refused.

## Audit

Every update, patch and delete (all collections, from any client) and every admin
action writes an `audit_log` row with before/after JSON in the same transaction.
Creates are not audited (maintainer, 2026-12-24): about 600 creates a day come from
AAPS, and the document's `srvCreated` / `subject` already say when and who.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v2/authorization/request/{accessToken}` | issue JWT |
| GET | `/api/v2/authorization/debug/check/{permission}` | does this JWT have the permission? |
| GET | `/api/v3/version`, `/api/v3/status`, `/api/v3/lastModified` | server info, permissions, last changes |
| GET / POST | `/api/v3/{collection}` | SEARCH / CREATE |
| GET / PUT / PATCH / DELETE | `/api/v3/{collection}/{identifier}` | READ / UPDATE / PATCH / DELETE |
| GET | `/api/v3/{collection}/history/{lastModified}` | changes since |
| GET | `/api/v1/entries.json`, `/api/v1/treatments`, `/api/v1/devicestatus.json` | xDrip+ follower (read-only) |
| WS | `/socket.io/` (namespace `/storage`) | push |
| GET | `/` | web page (graphs) |

## Web page (maintainer, 2026-12-28)

- The page design is from Claude Design (`sucrose-web`, 2026-12-28), adopted with as
  few changes as possible: `web/templates/home.html` (its index.html),
  `web/static/sucrose.js`, `sucrose.css`, `icon.svg`. sucrose's changes: its data
  calls point at `/data` and `/status` (`/api/` is the Nightscout API); the range
  limits come from the server setting (`GET /ranges`); mmol/L factor 18.0182; a hook
  that hands its pure functions to the Node tests; statistics from Go (below). Later
  design rounds are merged three ways (base: the previous design) so these changes
  stay.
- One menu for all pages: `web/templates/nav.html`, included by `home.html` and
  `admin.html` (2026-12-29; the two design files had kept a copy each).
- Glucose unit (2026-12-29; a server setting since 2026-12-30): chosen on the Admin
  page (Ranges section), stored in the database (`config.units`, audited), the same for
  every browser and for the alarm texts, as Nightscout's `DISPLAY_UNITS`. Changing it
  asks first: "Units should be consistent with connected phones. Save?"
- Views: **Timeline** (called Now until 2026-12-29; current glucose, trend, status; a pannable graph with carbs, bolus,
  SMB; 3 h – 7 d with date stepping; window figures; a list of carbs and insulin),
  **Days** (each day small on one scale, 12 at a time ending on a chosen day; a
  Today button), **Statistics** (7/14/30/90 days: figures,
  time in ranges with consensus goals, a typical day as percentile bands, all days
  or compared with the period before, by time of day, by weekday, each day's
  ranges, insulin and carbs). This covers most of the PR 11 statistics report.
- **Statistics** (maintainer, 2026-12-28, PR 11): the Statistics view's numbers are
  computed in Go (`internal/stats`, `GET /stats?days=7|14|30|90&tz=Area/City`, in the
  browser's time zone; `time/tzdata` is compiled in). Mean, population SD, CV =
  SD/mean, GMI = 3.31 + 0.02392 × mean (shown greyed with "needs 14 days and 70%
  sensor wear" unless the consensus condition holds), shares per range (the high
  limit counts as in range), sensor wear (readings / 288 a day), per day with data:
  bolus, SMB, carbs; by 4-hour block, weekday and day; the typical day as 5/25/50/75/
  95 % per quarter hour pooled with its neighbours; the period before (compared when
  it has readings on 70 % of its days); **events**: at least 15 minutes beyond a limit,
  ending once 15 minutes back (or at a gap over 30 minutes), with count, average
  length and the 4-hour block most start in. "All days" draws raw readings from
  `/data`. The Timeline and Days views keep their small figures in the browser
  (sucrose.js, tested with Node). 90 days on demo.db: 165 ms, 40 KB.
- **Forecast** (maintainer, 2026-12-29): AAPS's prediction curves from the latest
  device status, drawn on the live Timeline only. AAPS sends up to five lists in
  `openaps.suggested.predBGs` (and `enacted` when it acted): IOB (insulin only), COB
  (with carbs), UAM (unannounced meal), ZT (zero temp) and aCOB (old AMA, left out);
  mg/dL every 5 minutes from the result's `timestamp`, up to 48 (4 hours). There is
  no single "projected" curve: AAPS's own graph draws these series. The newer of
  suggested and enacted is used, as Nightscout does. `/status` carries them as
  `forecast` (`at` in Unix seconds, lists per curve) when not older than 15 minutes,
  plus the settings as `curves`.
  - Settings on the Admin page (under the ranges, `POST /admin/forecast`, audited as
    `config.forecast`, kept on the server like the ranges): a checkbox and a color
    per curve; IOB and COB on by default; AAPS's colors (IOB #1e88e5, COB #fb8c00,
    UAM #c9bd60, ZT #00d2d2; in dark mode a default color takes AAPS's lighter one,
    a chosen color stays).
  - Drawing: regular dashed lines (drawn on the canvas, so the glucose line and its
    gaps are untouched). With a forecast to draw, the live view keeps its length and
    a third of it, at most 4 hours, comes after now, shaded faintly: 3 h = 2 h + 1 h,
    6 h = 4 + 2, 12 h = 8 + 4, 24 h = 20 + 4. That is only the starting position:
    dragging and › go on to the forecast's end in every range (maintainer,
    2026-12-29); past the starting position the view no longer follows now ("Now"
    goes back), but is still redrawn every 30 s. Over the forecast the readout shows each curve's value. Past days: none.
  - `demo-forecast.sh` uploads a fresh AAPS-like forecast through the API, as
    demo.db's device status is days old.
- **Date chooser** (maintainer, 2026-12-29): one month calendar of our own, on the
  Timeline and Days views (the browser's date input cannot gray single days). Weeks
  start on Sunday. A day with anything stored (a reading, a treatment or a device
  status) is shown normally; a day with nothing stored, between the first stored day
  and today, is gray but can be chosen, to look at the gap (2026-12-29); days before
  the first stored day, and days to come, are faded and can't be chosen. `GET /days?tz=Area/City` gives every
  local date with data: the store returns the distinct quarter hours with data (every
  zone's offset is whole quarter hours, so a quarter never spans two local days),
  Go turns them into dates. A year: about 70 ms, 5 KB, fetched each time the
  calendar opens. Days view addresses: `#days`, `#days/YYYY-MM-DD`.
- Not yet: basal insulin (profile schedule + temp basals, time zones): a later PR;
  insulin totals are bolus + SMB. Live push to the page (SSE) is dropped: the page
  refreshes every 30 s at about 2 ms per request.
- Plot library: **uPlot 1.6.32** (MIT), embedded; chosen over Chart.js, Plotly,
  Chartist, Frappe Charts, ApexCharts (not open source any more) and Perspective.
- `GET /data?from=&to=` (Unix s, from inclusive, to exclusive, ≤ 400 days):
  `{glucose, carbs, bolus, smb}` as `[time, value]` lists (SMBs not in bolus), gzipped
  when accepted. 180 days on demo.db: 160 ms, 221 KB gzipped (a stored instead of a
  generated sgv column would speed it up if ever needed). `GET /status`: iob, cob,
  loop, reservoir, pumpBattery, phoneBattery, trend; missing ones left out.
- Unit: mg/dL by default, mmol/L per browser (one decimal). Everything is stored in
  mg/dL.
- **Ranges** are a server setting (table `config`), the same for every browser:
  very low < 54, low < 70, high > 180, very high > 250 mg/dL by default (2019
  consensus), plus a **target level** (default 100) that is only the dashed line on
  the graphs (not AAPS's targets). `GET /ranges` gives them in mg/dL.
- **Admin page** `/admin` (the design's admin.html/admin.js; `/settings` redirects
  there), three sections:
  - Ranges: a plain form, `POST /admin` with veryLow, low, target, high, veryHigh in
    the browser's unit (`unit` mgdl|mmol; a missing target is 100), stored in whole
    mg/dL, very low < low < target < high < very high, 30–400. The server writes its
    error or "Saved." into `<p id="message">` and, after an error, the typed values
    into the inputs. Behind the login, `http.CrossOriginProtection`, audited
    (`config.ranges`).
  - Profile (read only; AAPS owns profiles): `GET /profile` from `internal/profile`:
    the newest profile set as AAPS sent it (schedules in its own unit), the Profile
    Switch treatments of the last 30 days (plus the last one without an end before
    them), and the switch in force with the values it carries (its `profileJson`).
    AAPS rules as the design read them: a running timed switch wins, otherwise the
    newest without an end; `originalProfileName`; `timeshift` ms → h;
    `originalDuration` (ms), then `durationInMilliseconds`, then `duration` (min);
    deleted switches left out. The main graph shows the active profile as a strip.
  - Log (read only): `GET /log?limit=50&before=<id>&kind=data|admin`, the audit log
    newest first with before/after JSON (never secrets); "data" = `doc.*`.
- Security: strict `Content-Security-Policy` (own scripts and styles only, no inline
  JavaScript or style attributes); every page, `/data`, `/status` and `/static/` need
  the login; the page writes text only, never HTML.

## Alarms (maintainer, 2026-12-30)

Background: `docs/alarms.md`. Decisions:
- First version: the `/alarm` Socket.IO namespace, glucose alarms, a "no data" alarm,
  snooze and automatic clear.
- Second (2026-12-30), from the newest device status, Nightscout's defaults, each its own
  group and switch: loop (no loop run, the newer of suggested and enacted, for 30 min →
  warning, 60 → urgent; also when the device status itself is old), reservoir (< 10 U
  warning, < 5 U urgent), pump battery and phone battery (< 30 % warning, < 20 % urgent;
  the phone's not while charging). Reservoir and batteries only from a device status at
  most 15 minutes old. Not planned for now: site, sensor and insulin age (AAPS shows them),
  a predicted-glucose alarm (AAPS's forecast is better), snooze from the web page.
- Saving the ranges, the unit or the switches applies to the alarms at once
  (`app.Config.AlarmsChanged` → `push.Hub.RefreshAlarms`).
- Glucose alarms use the Admin ranges: below very low → urgent, below low → warning,
  above high → warning, above very high → urgent. Saving the ranges asks first, as they
  now set the alarms on the follower phones. While a condition lasts and is not snoozed,
  the alarm is sent again at most every 5 minutes (about each new reading), and a
  `clear_alarm` when it ends or gets better.
- Each alarm can be switched off on the Admin page; all on by default (as Nightscout).
  Stored as `config.alarms`, audited.
- "No data": warning after 15 minutes without a reading, urgent after 30. Checked on
  each socket ping (every 25 s), so no extra goroutine.
- The text is built on the server in the server's unit, as Nightscout. AAPS shows only
  the title, so the title carries the value: "Urgent LOW 52 mg/dL", "Warning: no data for
  16 min". The message is Nightscout's: "BG Now: <value> <delta> <arrow> <unit>" plus IOB
  and COB from a device status at most 15 minutes old.
- Code: `internal/alarm` (Check, Tracker, Load; no HTTP, no SQL), `internal/push/alarms.go`
  (the namespace), `config.alarms` and `config.units` in the store, the Admin card,
  `alarms` in `/status` for the Timeline banner.
- Snooze: `ack(level, group, ms)` with the length the phone sends; it silences that alarm
  for every client and sends them `clear_alarm`. Kept in memory only (a restart forgets
  it, as Nightscout). Any token that may read and has subscribed may snooze. Each snooze
  writes one line to the Admin log.
- A client that subscribes during an alarm gets it at once.
- An Announcement treatment is also sent as `announcement` on `/alarm`.
- The Timeline shows a banner while an alarm is active (no sound).

## Basal (maintainer, 2026-12-30)

- Worked out on the server, `internal/basal` (no HTTP, no SQL), minute by minute as
  Nightscout: the running profile's basal schedule in its time zone (a Profile Switch's
  `profileJson`, else the stored profile of its name; the default profile before any
  switch), with the switch's percentage and time shift. A temp basal replaces it
  (`absolute`, else `percent` of the scheduled rate; none without either or without a
  length, as AAPS; a newer one ends the one before; `PUMP_SUSPEND` and
  `EMULATED_PUMP_SUSPEND` are 0). An extended bolus (Combo Bolus) adds its rate, unless it
  is emulated by a temp basal (AAPS uploads that too). OpenAPS Offline with
  `DISCONNECTED_PUMP` or `SUSPENDED_BY_PUMP` (older: reason `DISCONNECT_PUMP`) is 0; a
  suspended loop is not (the pump runs the profile).
- Before any profile: only temp basals count, and nothing is drawn where the rate is
  not known.
- `/data` sends `basal` segments `[from, to, rate, scheduled (-1 unknown), temp]` up to
  now; `/status` the rate now; the Statistics report each day's basal and the basal per
  day over the days with readings, as bolus and SMB.
- Page: a pale blue area in the bolus strip, the same height as the boluses, behind the
  bars, with the scheduled rate dashed; the info line shows the basal now, or at the
  picked time (no new status figure: the phone's status line is full). Totals: a Basal
  window figure, the Days line, and Statistics' insulin per day as the TDD with the
  basal's share; each day's insulin bar has a basal part. Rates with 2 decimals, totals
  with 1.

## License (maintainer, 2026-12-29)

AGPL-3.0-or-later, as Nightscout and AndroidAPS ("version 3 of the License, or (at
your option) any later version"); `LICENSE` is the same text as theirs. Copyright
"the sucrose contributors". Every dependency is permissive (BSD, MIT, ISC) and so
compatible; new ones must be too.

## Operations (maintainer, 2026-12-28, PR 14)

- Server: a new VPS, Ubuntu, amd64; host name **sucrose.example.org** (A/AAAA
  records to the VPS), nothing in front of it (no CDN); the provider's firewall allows
  only 22, 80, 443; SSH keys only; unattended-upgrades. Caddy from its own apt
  repository does HTTPS (Let's Encrypt) and proxies to the Unix socket.
- Layout: `/opt/sucrose/sucrose`, `/var/lib/sucrose/sucrose.db`, socket
  `/run/sucrose/sucrose.sock`; system user `sucrose`, Caddy in its group; every
  command runs as `sudo -u sucrose …`. `TZ` in the units set to the owner's time zone (only used for
  documents sent without `utcOffset`).
- **Backup**: `sucrose backup -db DB -dir DIR [-keep 14]`: a consistent copy while the
  server runs (`VACUUM INTO`, compacted), checked with `PRAGMA integrity_check`,
  named `sucrose-YYYYMMDD-HHMM.db`, the newest 14 kept, folder and files readable by
  `sucrose` only. Copying them off the server is the owner's job (sucrose makes no
  outgoing connections). Restore: stop, copy back, start.
- **Retention**: `sucrose prune -db DB [-devicestatus-days 30] [-deleted-days 90]
  [-days 0]`: device status older than 30 days (maintainer, 2026-12-29; was 90: only
  the newest is shown, by the page and by followers; older ones only explain past
  loop decisions; at 2–3 MB a day, 30 days is ~75 MB), documents marked deleted more than 90
  days ago, and (with `-days N`, off by default) entries, treatments and device
  status older than N days are removed. Profiles, food and settings are never
  removed (small; the newest profile must stay). One audit row per run
  (`retention.prune`, with the counts and rules), then `PRAGMA optimize`.
- Timers (maintainer, 2026-12-29): the backup every night (`sucrose-backup.timer`,
  03:30), the prune once a month (`sucrose-prune.timer`, the 1st at 03:00, before
  that night's backup; weekly until 2026-12-29: monthly keeps at most ~30 more days
  of device status, ~60–90 MB, and the file does not shrink anyway). Separate units, so each has its own journal and can be run by hand.
- Updates: build the release, copy the binary, `systemctl restart sucrose`;
  migrations run at start. Monitoring: systemd restarts on a crash;
  `/api/v3/version` answers without login for an uptime check.
- From the first real deployment on (the maintainer says the day), schema changes
  come only as new numbered migrations (AGENTS.md rule 5). Clean start: no import.
- Logs: stderr, collected by systemd's journal.
