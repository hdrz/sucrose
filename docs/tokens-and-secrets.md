# Tokens and secrets: how devices log in

A plain explanation for the maintainer (2026-12-27). The decisions themselves live in
`docs/design.md`, "Identity and permissions"; the exact wire format in
`docs/nightscout-api-v3.md`.

Think of the **access token** as a house key that never expires, and the **JWT** as a
day pass (8 hours) bought with that key. AAPS shows the key only to buy a pass, and
shows the pass with every request.

## 1. You create the token once

```
./sucrose apiuser add -db dev.db phone uploader
→ phone-84a4b18b9c1f9629
```

sucrose stores only the SHA-256 of the token and the role (`uploader` or `follower`),
never the token itself. That is why it is shown only once, and why a stolen copy of
the database holds no working token. Lost it? `sucrose apiuser token -db FILE phone`
makes a new one; the old one stops working.

## 2. You type it into the phone

AAPS → NSClient v3 settings: the URL (`https://sucrose.example.org`) and the access
token. One subject per device: the master phone is an `uploader`, a parent's phone
running AAPS as a follower is a `follower`.

## 3. AAPS swaps the token for a JWT

```
AAPS                                   sucrose
 │ GET /api/v3/status                    │
 │ Authorization: Bearer   (empty)  ───▶ │ no JWT → 401
 │ GET /api/v2/authorization/            │
 │     request/phone-84a4…          ───▶ │ SHA-256(token) → finds "phone", role uploader
 │                                  ◀─── │ {"token":"<JWT>","exp":…}  (8 h)
 │ GET /api/v3/status                    │
 │ Authorization: Bearer <JWT>      ───▶ │ 200 + permissions
```

The JWT contains the access token and an expiry time, signed with sucrose's secret key
(32 random bytes made on the first `serve`, kept in the database). Nobody can change a
JWT or make one without that key.

## 4. Every request after that

AAPS sends `Authorization: Bearer <JWT>`. sucrose:

1. checks the signature and expiry (pure computation, no database);
2. takes the access token out of the JWT, hashes it, and looks the subject up (one
   small database read);
3. turns the role into permissions and checks the one this call needs, e.g.
   `api:treatments:create`.

Step 2 is why `apiuser delete` or `apiuser token` locks a phone out on its very next
request, not up to 8 hours later.

## 5. What each role does with it

AAPS reads `/api/v3/status` to learn what it may do:

| Role | Permissions | `/status` shows | AAPS then… |
|---|---|---|---|
| `uploader` | `*` | `crud` everywhere | uploads glucose, treatments, device status |
| `follower` | `api:*:read`, `api:settings:*` | `r` everywhere, `crud` on settings | only downloads; uses `settings` as the client-control mailbox |

`crud` = create, read, update, delete. Because a follower's status is not "full", AAPS
also asks `GET /api/v2/authorization/debug/check/api:settings:create` (and `…:update`)
to be sure it may write there.

## 6. Expiry and revocation

- **After 8 hours** the JWT expires; sucrose answers 401, AAPS quietly repeats step 3.
  You notice nothing.
- **After `apiuser delete` or `apiuser token`**: the next request gets 401; AAPS tries
  step 3, gets 401 there too, and shows "invalid access token". Type the new token into
  the phone.

## 7. Still to come

- **Live push (PR 9):** AAPS's websocket sends the raw access token (not the JWT) in
  its `subscribe` message; sucrose checks it the same way, by hash.
- **xDrip+ (PR 8)** does not use JWTs: its Nightscout follower sends an `api-secret`
  header with the SHA-1 of a secret. Nightscout also accepts the SHA-1 of an access
  token there; how exactly is still to be checked in its source (it may mean storing a
  SHA-1 of the token too). Until then, `follower` means an AAPS follower phone.

## Tokens versus secrets: how strong must they be?

Nightscout demands **at least 12 characters** and warns below **60 bits of entropy**
("use a mix of small and CAPITAL letters, numbers and non-alphanumeric characters such
as !#%&/"). Checked in its source (`lib/server/env.js`) and README, 15.0.9: this rule
is for **`API_SECRET`**, the passphrase a *person* chooses, not for access tokens.

- **Access tokens are machine-made.** The 16 hex digits come from the operating
  system's secure random generator: 64 random bits, above Nightscout's 60. At 10,000
  guesses a second, trying them all takes about 58 million years. The name in front is
  not secret and needs not be. Capitals and special characters only help when a
  person picks a password (people pick predictable ones); a random string is already
  unpredictable, and special characters would need escaping in the URL the token
  travels in. The format also stays the same as Nightscout's.
- **The v1 API secret for xDrip+ (PR 8, `sucrose set-secret`)** is chosen by you, so
  it gets Nightscout's rules: at least 12 characters, a warning below 60 bits
  (maintainer, 2026-12-27).
- **Web-page passwords** need at least 10 characters, with a warning below 60 bits
  (maintainer, 2026-12-28). Guessing is slow anyway: bcrypt, and each wrong password
  makes the address wait twice as long (1 s, 2 s, 4 s … up to 5 minutes).

## One security note

The access token travels in the URL path (`/api/v2/authorization/request/phone-84a4…`),
as in Nightscout. Caddy writes no access log unless the Caddyfile has a `log` line; if
logging is turned on, tokens show up in it. To be covered in the deploy notes (PR 12).
