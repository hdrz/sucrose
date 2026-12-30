# Nightscout API v3 – the contract sucrose implements

sucrose plays the **server** side of this API (see `docs/design.md`): AAPS and xDrip+
talk to sucrose as if it were Nightscout. Where this document describes Nightscout's
behaviour, sucrose must behave the same for the calls listed under "What clients call".

Collected 2026-12-24 from the Nightscout source (`nightscout/cgm-remote-monitor`,
master, latest release v15.0.9; API v3 version 3.0.5): `lib/api3/swagger.yaml`,
`lib/api3/doc/*.md`, the README "API v3" section, and the code under `lib/api3/` and
`lib/authorization/`. Every Nightscout site also serves its own spec at
`/api/v3/swagger-ui-dist/`.

## Basics

- Base URL: `https://<site>/api/v3`. **HTTPS only**: plain HTTP gets `403 Not using SSL/TLS`.
- JSON in and out. READ, SEARCH and HISTORY can also return CSV or XML (`.csv` / `.xml`
  suffix or an `Accept` header); we only need JSON.
- Every response body has `status` (copy of the HTTP code) and, for reads, `result`.
- Collections: `entries` (CGM / meter glucose), `treatments` (insulin, carbs, notes, …),
  `devicestatus` (pump/loop/uploader state), `profile` (targets, ISF, carb ratio,
  basal), `food`, `settings` (per-app storage, needs admin permission).

## Authentication

- `API_SECRET` **does not work** in v3. Clients use an *access token* for a subject
  (in Nightscout: Admin tools → Subjects; in sucrose: `sucrose apiuser add`), shaped
  `<name>-<16 hex>`, e.g. `phone-1a2b3c4d5e6f7a8b`, whose roles grant the permissions.
- The JWT response, as Nightscout sends it: `{"token": "<jwt>", "sub": "<name>",
  "permissionGroups": [[…]], "iat": <s>, "exp": <s>}`; the JWT payload holds
  `accessToken`, `iat`, `exp`.
- Exchange the access token for a JWT:
  `GET /api/v2/authorization/request/<accessToken>` → JSON with `token`, `sub`,
  `iat`, `exp` (seconds). **JWT lifetime is 8 hours.**
- Send `Authorization: Bearer <jwt>` on every v3 call. v3 only accepts a JWT there; the
  raw access token as Bearer, `?token=` or `API_SECRET` do not authenticate v3.
- Missing/bad JWT → `401`; valid JWT without the permission → `403 Missing permission api:<col>:<op>`.
- Failed authentication attempts are delayed by the server (default 5 s per failure) and
  show up as a "wrong credentials" notification on the Nightscout site.
- Permissions are Shiro-style: `api:<collection>:<read|create|update|delete|admin>`.
  `GET /status` lists what the current JWT may do per collection (`"crud"`, `"r"`, …).

## Operations

`/version` and `/status` (Nightscout 15.0.9, API 3.0.5), checked in both sources
2026-12-27:
- Body `{"status":200,"result":{"version","apiVersion","srvDate","storage":{"storage",
  "version"},"apiPermissions"}}`. `apiPermissions` maps each collection to letters from
  `crud`. Nightscout leaves out collections without rights, but AAPS's parser **needs all
  six keys** (`devicestatus entries food profile settings treatments`), so sucrose always
  sends all six (`""` for none). AAPS ignores unknown keys and does not check the
  version.
- AAPS always sends `Authorization: Bearer <jwt>` (plain `Bearer` before it has one),
  and refreshes the JWT once on `401` **or** `403`. A refresh answered with `401` means
  "invalid token". It also sends `Date: <epoch ms>`; current Nightscout does not check
  it.
- When `/status` does not show full rights, AAPS asks
  `GET /api/v2/authorization/debug/check/api:settings:create` (and `…:update`):
  `200 {"check":true}` or `401 {"status":401,"message":"Unauthorized",
  "description":"Invalid/Missing"}`.

| Op | Request | Notes |
|---|---|---|
| VERSION | `GET /version` | public; `version`, `apiVersion`, `srvDate`, storage |
| STATUS | `GET /status` | as VERSION + `apiPermissions` (see below) |
| LAST MODIFIED | `GET /lastModified` | `result.srvDate` + `result.collections.<col>` = last change (ms) |
| SEARCH | `GET /<col>?filters&sort…&limit&skip&fields` | only valid (not deleted) docs |
| READ | `GET /<col>/<identifier>` | `404` unknown, `410` deleted; `If-Modified-Since` → `304` |
| CREATE | `POST /<col>` | `201` + `identifier`, `lastModified`, `Location`; `200` + `isDeduplication` if it merged with an existing doc |
| UPDATE | `PUT /<col>/<identifier>` | full replace; inserts (`201`) if missing; `If-Unmodified-Since` → `412` on conflict |
| PATCH | `PATCH /<col>/<identifier>` | partial; `404` if missing; sets `modifiedBy` |
| DELETE | `DELETE /<col>/<identifier>` | soft delete (shows in HISTORY with `isValid:false`); `?permanent=true` really deletes |
| HISTORY | `GET /<col>/history/<lastModifiedMs>` | all inserts/updates/deletes with `srvModified` **>** the value, ascending; `ETag: W/"<max srvModified>"`. Preferred over the `Last-Modified`-header variant (that one loses milliseconds). |

### Search parameters

- Filters: `<field>$<op>=<value>`, ops `eq ne gt gte lt lte in nin re`
  (`in`/`nin` take `a|b|c`). A plain `field=value` means `eq`. Values that look like
  numbers become numbers, `true`/`false` booleans.
- For `date`, `srvModified`, `srvCreated` and `created_at` the value may be epoch ms,
  epoch s, or ISO 8601; it is normalised (ms for `date`, ISO-Z string for `created_at`).
- `sort=<field>` or `sort$desc=<field>` (not both → `400`).
- `limit` default and maximum = `API3_MAX_LIMIT` (1000 by default; more → `400`).
  `skip` for paging.
- `fields=date,sgv,direction` projection (default `_all`).
- Values: a number in a string becomes a number, `true`/`false` booleans, `'text'` in
  single quotes stays text. For `date`, `srvModified`, `srvCreated` a date string
  becomes ms; for `created_at` any date becomes an ISO string in UTC.
- `settings` search needs `api:settings:admin`; deleted documents never appear. sucrose
  differences (field names, regex syntax, `filter_parameters`): `docs/design.md`,
  "v3 search".
- Example: last 3 h of CGM data:
  `GET /entries?type=sgv&date$gte=<ms>&sort$desc=date&limit=1000&fields=date,sgv,direction`

## Common document fields

| Field | Who sets it | Notes |
|---|---|---|
| `identifier` | server | UUID v5 of `device + "_" + date [+ "_" + eventType]` (namespace bytes `"NightscoutRocks!"`). Immutable. Keep it: it is the key for READ/PUT/PATCH/DELETE. Docs from API v1 have none; v3 then uses the Mongo `_id` as identifier. |
| `date` | client, **required** | epoch ms (number; must be > 2000-01-01). Immutable after create. |
| `utcOffset` | client or server | minutes, −1440…1440; parsed from an ISO `date` if given. Send it explicitly. Immutable. |
| `app` | client, **required** | e.g. `"sucrose"`. Immutable. |
| `device` | client | free text; part of the identifier/dedup key. Immutable. |
| `created_at` | server (fallback) | ISO copy of `date`, written for v1 clients. |
| `srvCreated`, `srvModified` | server | epoch ms, server clock. Only on docs written via v3; HISTORY/SEARCH fill them from `date`/`created_at` for older docs. |
| `subject`, `modifiedBy` | server | security subject that created / last changed it. |
| `isValid` | server | `false` only in HISTORY, marking a deleted doc. |
| `isReadOnly` | client | `true` locks the doc forever (`422` on change). Do not use. |

## Collections we care about

### entries (glucose)

- `type`: `sgv` (CGM), `mbg` (meter), `cal` (calibration).
- `sgv`: glucose **always in mg/dL**, even when the site displays mmol/L
  (mmol/L = mg/dL ÷ 18.0182). Some old docs store it as a string (`"171"`) – parse both.
- `direction`: `DoubleUp`, `SingleUp`, `FortyFiveUp`, `Flat`, `FortyFiveDown`,
  `SingleDown`, `DoubleDown`, `NOT COMPUTABLE`, `RATE OUT OF RANGE`, `NONE`.
- Also `noise`, `filtered`, `unfiltered`, `rssi`, `units`, `dateString`.
- Typical CGM: one entry every 5 min (288/day, ~105 000/year); some sensors 1 min.
- Dedup (v1-written docs): same `date` + `type`.

### treatments (insulin, carbs, events)

- `eventType` (immutable): `Meal Bolus`, `Snack Bolus`, `Correction Bolus`,
  `Carb Correction`, `Combo Bolus`, `BG Check`, `Note`, `Announcement`, `Exercise`,
  `Temp Basal`, `Profile Switch`, `Temporary Target`, `Site Change`, `Sensor Start`,
  `Sensor Change`, `Insulin Change`, `Pump Battery Change`, … (free text in practice;
  loop apps add their own).
- Values: `insulin` (U), `carbs`, `protein`, `fat` (g), `glucose` + `glucoseType`
  (`Finger`/`Sensor`/`Manual`) + `units` (`mg/dl`/`mmol/l`), `duration` (min),
  `preBolus` (min), `splitNow`/`splitExt` (%), `percent`/`absolute` (temp basal),
  `targetTop`/`targetBottom`, `profile`, `reason`, `notes`, `enteredBy`.
- Docs uploaded through API v1 (many uploaders: xDrip+, Loop, older AAPS) may have only
  `created_at` and no `date`: **filter treatments by `created_at`**, and accept either
  field when storing.
- Dedup (v1-written docs): same `created_at` + `eventType`.

### profile

- Targets, ISF, carb ratio, basal schedule, `units`, timezone, under `store.<name>`.
  Useful later for the target range on graphs; optional.

### devicestatus

- Loop/pump state (IOB, COB, battery, predictions). Large and frequent; skip unless needed.

## What clients call (verified in client source, 2026-12)

### AAPS 4.0.x, NSClient v3

Checked again against AAPS 4.0.2 (2026-12-30); every new call was tried against sucrose.

Source: `nightscout/AndroidAPS` – `core/nssdk/.../networking/NightscoutApi.kt`,
`plugins/sync/.../nsclientV3/NSClientV3Plugin.kt`, `.../services/NSClientV3Service.kt`,
`.../nsclientV3/clientcontrol/*`.

| Call | Use |
|---|---|
| `GET /api/v2/authorization/request/<token>` | get the JWT |
| `GET /api/v3/status`, `GET /api/v3/lastModified` | server check, change detection |
| `GET /api/v3/entries?sort$desc=date&type=sgv` | latest glucose |
| `GET /api/v3/entries?sort=date&date$gt=<ms>&limit=<n>` | glucose since |
| `GET /api/v3/treatments?sort=created_at&created_at$gt=<iso>&limit=<n>` | treatments since |
| `GET /api/v3/{entries,treatments,devicestatus,profile,settings}/history/<ms>?limit=<n>` | changes since |
| `POST /api/v3/{entries,treatments,devicestatus,profile,food,settings}` | upload |
| `PATCH /api/v3/{entries,treatments,food,settings}/<id>` | update (food: only the fields a user edits; `null` clears one; since 4.0.2) |
| `PUT /api/v3/settings/<id>` | upsert a settings doc |
| `DELETE /api/v3/{entries,treatments,food,settings}/<id>[?permanent=true]` | delete (food: soft delete, since 4.0.2) |
| `GET /api/v3/profile?…` (latest), `GET /api/v3/food?limit=`, `GET /api/v3/settings[/<id>]` | read |
| `GET /api/v3/treatments?pumpSerial$re=.&srvCreated$gt=0[&subject$nin='<a>\|<b>']&fields=subject&limit=1` | Full sync on a master (since 4.0.2): which subjects wrote pump records; asked again with each answer added to the quoted `nin` list until the result is empty |
| `/api/v2/authorization/roles`, `/subjects`, `/debug/check/<perm>` | newer admin/pairing helpers; check whether pairing needs them |

- Polling: every 5 min (1 min when its last glucose value is more than 5 min old)
  whenever websockets are off or not connected (`needsPolling()`). Uploads are triggered
  by changes on the phone, not by the websocket.
- Websocket: Socket.IO at `<url>/storage` (`create`, `update`, `delete`) and optionally
  `<url>/alarm` (`announcement`, `alarm`, `urgent_alarm`, `clear_alarm`).
- **Version:** since 4.0.2 AAPS shows a notice when the server's `version` is below
  15.0.9 (the sync goes on). sucrose reports 15.0.9.
- **Client control** (follower phone → master phone): the follower writes HMAC-signed
  envelopes to `settings` (`aaps_clientcontrol_hello_<clientId>`,
  `aaps_clientcontrol_cmd_<clientId>_<counter>`). The master receives them **only via
  websocket push** ("There is no polling path") and acks back through `settings`. A
  round trip has about 8 s (`validUntil`). The server only stores and relays the
  documents; it never sees the pairing secret.

### xDrip+ in Nightscout-follower mode

Source: `NightscoutFoundation/xDrip` – `cgm/nsfollow/NightscoutFollow.java`,
`NightscoutFollowService.java`. Read-only, polling only, no socket.

| Call | Use |
|---|---|
| `GET /api/v1/entries.json?count=<n>&rr=<ts>` | latest glucose |
| `GET /api/v1/entries.json?count=<n>&find[date][$gt]=<ms>&rr=<ts>` | glucose since |
| `GET /api/v1/treatments` | treatments |
| `GET /api/v1/devicestatus.json?count=1` | latest device status |

- Auth header `api-secret: <sha1 hex of the API secret>`. `rr` is only a cache-buster.
- Absolute paths: the server must be at the root of its host name.
- Wakes about 10 s after the next expected reading (last reading + sample period + the
  user's lag setting).

## AAPS quirks found in its client (2026-12-28, AAPS master)

Read in AAPS's own contract tests (`core/nssdk/src/jvmTest/.../networking`,
`NsSdkWireFormatTest`); sucrose keeps Nightscout's behaviour in both cases.

- **Clock skew:** AAPS treats a `401` whose body contains `Date header out of tolerance`
  as a wrong phone clock (and does not refresh its token). Current Nightscout no longer
  checks the `Date` header, so neither does sucrose; AAPS never sees that answer.
- **`lastModified` key for food:** AAPS's `LastModified` model read the collection
  times under `foods`, but Nightscout (and sucrose) send `food`, so AAPS always read 0
  for food. Fixed in AAPS 4.0.2 (#5675): it now reads `food`.

## Socket.IO server protocol (what sucrose must speak)

Nightscout uses Socket.IO 4.8 (Engine.IO protocol 4). Websocket transport only:

1. Client opens `wss://<host>/socket.io/?EIO=4&transport=websocket`.
2. Server sends the Engine.IO open packet:
   `0{"sid":"…","upgrades":[],"pingInterval":25000,"pingTimeout":20000,"maxPayload":1000000}`.
3. Client connects to the namespace: `40/storage,` → server answers `40/storage,{"sid":"…"}`.
4. Client emits with ack id:
   `42/storage,<n>["subscribe",{"accessToken":"…","collections":["entries","treatments"]}]`
   → server acks `43/storage,<n>[{"success":true,"collections":[…]}]`
   (or `{"success":false,"message":"…"}`).
5. Server pushes `42/storage,["create",{"colName":"treatments","doc":{…}}]`,
   `…["update",{…}]`, `…["delete",{"colName":"…","identifier":"…"}]`.
6. Heartbeat: the server sends `2` every `pingInterval`; the client answers `3`. No answer
   within `pingTimeout` → close.

The subscribe takes the raw **access token** (not a JWT). Each collection needs
`api:<col>:read`; `settings` needs `api:settings:admin`. The packet format here is from
the Socket.IO v4 protocol; check it against AAPS's socket client before the push PR.

## Writing a treatment (example of what AAPS sends)

```
POST /api/v3/treatments
Authorization: Bearer <jwt>
Content-Type: application/json

{"date": 1766577600000, "utcOffset": 120, "app": "sucrose", "device": "sucrose",
 "eventType": "Meal Bolus", "carbs": 45, "insulin": 4.5, "enteredBy": "alice"}

→ 201 {"status":201, "identifier":"…", "lastModified":1766577601234}
```

- `identifier`: a client-sent one is **kept** (Nightscout only logs a warning when it
  differs); otherwise it is the UUID v5 (namespace bytes `NightscoutRocks!`) of
  `device + "_" + date [+ "_" + eventType]`, with JavaScript's text for a missing device
  (`"undefined"`) and `date` already normalised to ms.
- A POST whose identifier is already stored replaces that doc (`200`,
  `isDeduplication:true`, `Location`; needs `update` permission, immutable fields must
  match, read-only docs → `422`) instead of adding a second one, so client retries are
  safe. Nightscout also matches docs **without** an identifier by fallback fields (v1
  data); sucrose stores none, so it matches by identifier only (maintainer, 2026-12-27).
- Before validation, `date` (or else `created_at`) is normalised: ms, seconds (a value
  below 2000-01-01 as ms), a number in a string, ISO 8601 or RFC 2822 → `date` in ms,
  `created_at` as UTC ISO with ms, `utcOffset` from the string's zone (server zone for a
  number) when missing. Then `date > 946684800000`, `utcOffset` within ±1440, `app` a
  non-empty string, or `400`.
- Server fields: `srvCreated` and `srvModified` (unique and never decreasing, so HISTORY
  never skips a write), `subject` = the caller's subject name.
- Deliberate differences: Nightscout HTML-sanitises text fields; sucrose stores documents
  as sent (numbers keep their exact text) and escapes on output. Nightscout's
  treatment-duration normalisation on replace (adds `endmills`,
  `durationInMilliseconds`, rounds `duration`) is not copied. JSON only: CSV/XML → `406`.

## Nightscout server settings sucrose mirrors

- `API3_MAX_LIMIT` (1000) – page size cap.
- `API3_DEDUP_FALLBACK_ENABLED` (on), `API3_CREATED_AT_FALLBACK_ENABLED` (on) – see above.
- `API3_AUTOPRUNE_<COL>` (off) – Nightscout's age-based deletion; sucrose's own
  retention rule is in `docs/design.md`.
- `API3_SECURITY_ENABLE` (on) – sucrose has no switch to turn security off.

## Error codes

`400` bad parameter/body (`Bad or missing date field`, `… app field`, `… utcOffset
field`, `Parameter limit out of tolerance`, `Field X cannot be modified`), `401` no/bad
JWT (get a new one), `403` permission or HTTP, `404` unknown collection/document, `406`
format, `410` deleted, `412` changed since `If-Unmodified-Since`, `422` read-only doc,
`500` storage error.
