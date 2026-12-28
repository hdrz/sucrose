-- 0001_init: the whole schema (see docs/design.md, "Data model").
-- Until the first deployment this file is edited directly; afterwards, add 0002_….

-- Nightscout documents of all six collections. The complete JSON is in doc (the
-- source of truth); the other columns are copies of the fields the API searches,
-- sorts or deduplicates on, written in the same statement.
CREATE TABLE docs (
  id           INTEGER PRIMARY KEY,
  collection   TEXT    NOT NULL,             -- entries, treatments, devicestatus, profile, food, settings
  identifier   TEXT    NOT NULL,             -- v3 identifier
  date         INTEGER,                      -- event time, epoch ms
  created_at   TEXT,                         -- ISO 8601 copy of date
  srv_created  INTEGER NOT NULL,             -- server insert time, epoch ms
  srv_modified INTEGER NOT NULL,             -- server last-change time, epoch ms
  is_valid     INTEGER NOT NULL DEFAULT 1,   -- 0 = soft-deleted
  type         TEXT,                         -- entries: sgv / mbg / cal
  event_type   TEXT,                         -- treatments: Meal Bolus, Temp Basal, …
  doc          TEXT    NOT NULL,             -- the complete JSON document
  -- For graphs: computed from the JSON when read, not stored twice.
  sgv          REAL GENERATED ALWAYS AS (json_extract(doc, '$.sgv'))     VIRTUAL,
  insulin      REAL GENERATED ALWAYS AS (json_extract(doc, '$.insulin')) VIRTUAL,
  carbs        REAL GENERATED ALWAYS AS (json_extract(doc, '$.carbs'))   VIRTUAL,
  UNIQUE (collection, identifier)
);
CREATE INDEX docs_date     ON docs (collection, date);
CREATE INDEX docs_modified ON docs (collection, srv_modified);
CREATE INDEX docs_created  ON docs (collection, created_at); -- AAPS: treatments since created_at

-- Web-page users (basic auth).
CREATE TABLE users (
  name          TEXT PRIMARY KEY,
  password_hash TEXT NOT NULL                -- bcrypt
);

-- API clients (AAPS phones, xDrip+).
CREATE TABLE subjects (
  name       TEXT PRIMARY KEY,
  token_hash TEXT NOT NULL UNIQUE,           -- SHA-256 hex of the access token <name>-<16 hex>
  token_sha1 TEXT NOT NULL UNIQUE,           -- SHA-1 hex of the same token: xDrip+ sends it as api-secret
  roles      TEXT NOT NULL                   -- role name: uploader or follower
);

-- Settings, one JSON value each (e.g. "ranges": the glucose range limits).
CREATE TABLE config (
  name  TEXT PRIMARY KEY,
  value TEXT NOT NULL                        -- JSON
);

-- Server secrets: JWT signing key, v1 API secret hash.
CREATE TABLE keys (
  name  TEXT PRIMARY KEY,
  value TEXT NOT NULL                        -- hex
);

-- Every update, patch and delete, and every admin action (design.md, "Audit").
CREATE TABLE audit_log (
  id          INTEGER PRIMARY KEY,
  at          INTEGER NOT NULL,              -- epoch ms
  who         TEXT    NOT NULL,              -- subject, web user or "cli"
  action      TEXT    NOT NULL,              -- e.g. user.add, subject.token, key.create
  collection  TEXT    NOT NULL,              -- docs collection, or users / subjects / keys
  identifier  TEXT    NOT NULL,
  before_json TEXT,                          -- NULL for a create
  after_json  TEXT                           -- NULL for a delete
);
CREATE INDEX audit_log_at ON audit_log (at);
