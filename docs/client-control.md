# Client control: how a follower phone talks to the master

A plain explanation (2026-12-30), from the AAPS 4.0.2 source
(`core/nssdk/.../localmodel/clientcontrol/`, `plugins/sync/.../nsclientV3/clientcontrol/`).
The calls themselves are listed in `docs/nightscout-api-v3.md`.

## The server is only a mailbox

The phones never connect to each other. Everything goes through the server, which
stores documents and passes them on; it cannot read or forge a command.

- **Data** goes up from the master: glucose, treatments, device status. A follower reads
  them back, live over the websocket (or by polling every 5 minutes when it is down).
- **Commands** go the other way, through the `settings` collection:
  1. The follower writes `aaps_clientcontrol_cmd_<clientId>_<counter>`, a *signed
     envelope*: the command plus an HMAC signature made with a secret only the two phones
     share.
  2. The server stores it and pushes it to the master over the websocket. The master
     hears of commands **only** through this push; it never polls for them.
  3. The master checks the signature, that the counter is higher than the last one it
     accepted (no replays), and that the time is within ±5 minutes. It runs the command
     and writes an answer (ack) back to `settings`, which the follower picks up.
  4. A command that waits for an answer is valid for about 8 seconds; after that the
     master refuses it as expired.

sucrose stores and pushes these documents like any others. The follower's token needs
read rights on everything and create/update rights on `settings`: the `follower` role.

## Pairing: how the two phones get the shared secret

### With a PIN (works with sucrose)

1. You make the follower's token on the server: `sucrose apiuser add NAME follower`, and
   enter it in the follower's AAPS.
2. The master writes an offer, `aaps_clientcontrol_offer_<clientId>`, to `settings`. It
   holds the pairing secret, encrypted with a key made from an 8-digit PIN that the master
   shows on its screen.
3. You type the PIN on the follower. It reads the offer and decrypts the secret; a wrong
   PIN simply fails. The master then deletes the offer.

### With a QR code (not supported by sucrose yet)

Here the master makes the follower's token itself, so nothing has to be done on the
server:

1. It creates the role `aaps-client`: read everything, write only to `settings`
   (`api:settings:create`, `api:settings:update`), `api:settings:admin` (needed to list
   `settings` and follow it over the websocket), and acknowledge alarms
   (`notifications:*:ack`). Each time it uses the role it sets it back to exactly this.
2. It creates a token named `aaps-<client name>` with only that role. It never touches a
   token with other roles: those are the user's own.
3. It shows a QR code holding the server address, that token, the pairing secret and the
   master's public signing key. The follower scans it and is set up and paired in one
   step. The master blocks screenshots: whoever reads the code gets a working token and
   the right to send commands.

**Why AAPS has it:** one scan instead of making a token on the server and copying it;
each follower gets its own token with exactly the rights it needs, and the master can
remove it again.

**Why sucrose does not support it:** the master creates the role and the token through
Nightscout's admin API, `/api/v2/authorization/roles` and `/api/v2/authorization/subjects`,
which needs the master's token to be an admin token. sucrose has no such API: tokens are
made only from the server's shell (`sucrose apiuser`), which keeps the power to create
tokens off the phones. sucrose's `follower` role already has the same rights as
`aaps-client`, snoozing alarms included: in sucrose any token that may read and has
subscribed to `/alarm` may snooze (`docs/alarms.md`).

Supporting the QR code would mean building that admin API and letting the master's token
create and delete tokens. It is on the roadmap as "QR set-up (later)".
