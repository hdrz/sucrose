# Nightscout API v3 – reference for sucrose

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

- `API_SECRET` **does not work** in v3. You need an *access token* for a subject
  (Nightscout → Admin tools → Subjects, e.g. `sucrose-1a2b3c4d5e6f7a8b`) with suitable
  roles (`readable` to read; `careportal` or a custom role with `api:treatments:create`
  etc. to write).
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

| Op | Request | Notes |
|---|---|---|
| VERSION | `GET /version` | public; `version`, `apiVersion`, `srvDate`, storage |
| STATUS | `GET /status` | as VERSION + `apiPermissions` |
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

## Writing a treatment (example)

```
POST /api/v3/treatments
Authorization: Bearer <jwt>
Content-Type: application/json

{"date": 1766577600000, "utcOffset": 120, "app": "sucrose", "device": "sucrose",
 "eventType": "Meal Bolus", "carbs": 45, "insulin": 4.5, "enteredBy": "alice"}

→ 201 {"status":201, "identifier":"…", "lastModified":1766577601234}
```

- Do not send `identifier`; the server computes it (a mismatching one is only warned
  about). Store the returned identifier.
- Posting again with the same `device` + `date` + `eventType` updates the same doc
  (`200`, `isDeduplication:true`) instead of making a second one – so a retried POST
  is safe, but two different entries need different times or event types.
- Text fields are HTML-sanitised by the server (except in `settings`).

## Keeping a local copy in sync

1. Remember, per collection, the highest `srvModified` seen (`ETag` of the last
   HISTORY response).
2. `GET /<col>/history/<thatValue>?limit=1000`; upsert each doc by `identifier`; a doc
   with `isValid:false` means delete locally. Repeat while a full page comes back.
3. `GET /lastModified` is a cheap check whether anything changed at all.
4. First import: HISTORY from 0 returns the whole collection oldest-first (could be
   years of CGM data); for a limited backfill use SEARCH with `date$gte` /
   `created_at$gte` instead, then switch to HISTORY.
5. Gotcha: docs written by API v1 have no `srvModified`; HISTORY uses their `date` /
   `created_at` instead, so a later v1 *edit* of an old doc is not seen. A periodic
   re-SEARCH of the last day or two catches those.

Real-time push (Socket.IO on `/storage`) exists but needs a long-lived connection, which
does not fit a CGI program; only v3 changes are broadcast anyway.

## Server-side settings that affect us

- `API3_MAX_LIMIT` (1000) – page size cap.
- `API3_DEDUP_FALLBACK_ENABLED` (on), `API3_CREATED_AT_FALLBACK_ENABLED` (on) – see above.
- `API3_AUTOPRUNE_<COL>` (off) – if a site sets it, old records vanish from Nightscout;
  our local copy then becomes the only long-term history. HISTORY will not report pruned
  docs as deleted, so we must not treat "missing upstream" as "deleted".
- `API3_SECURITY_ENABLE` (on) – off means no auth at all; never rely on it.

## Error codes

`400` bad parameter/body (`Bad or missing date field`, `… app field`, `… utcOffset
field`, `Parameter limit out of tolerance`, `Field X cannot be modified`), `401` no/bad
JWT (get a new one), `403` permission or HTTP, `404` unknown collection/document, `406`
format, `410` deleted, `412` changed since `If-Unmodified-Since`, `422` read-only doc,
`500` storage error.
