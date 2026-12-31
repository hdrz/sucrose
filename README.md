# sucrose

A small, fast Nightscout-compatible server for one person's diabetes data. AAPS on the
phone uploads to it, AAPS and xDrip+ followers read from it, and a web page shows the
graphs. It is one static Go binary and one SQLite file.\
Design: [docs/design.md](docs/design.md).\
Developed with the help of Claude code.

Status: early development.\
Versions covered: AAPS 4.0.2, Nightscout 15.0.9 (API v3 3.0.5).

> [!WARNING]
> This code is meant to be used by someone who understands the risks of using your
> own software for diabetes management. If you use this code to build your own
> `sucrose` app, **you take full responsibility**.\
> I suggest you read the docs in `docs/` dir, read the source, and try to understand
> as much as you can.

sucrose is not a medical device. Check your pump or CGM app before acting on a number.

## Screenshots

All made-up demo data. The first four are from a phone, the last from a desktop
browser. Light/Dark theme follows your system choice.

<p>
  <img src="docs/screenshots/timeline-phone.png" width="200" alt="Timeline on a phone: current glucose, loop status, the last 24 hours with boluses, the basal rate and the profile in use">
  <img src="docs/screenshots/timeline-phone-dark.png" width="200" alt="The same Timeline in dark mode">
  <img src="docs/screenshots/days-phone.png" width="200" alt="Days: each day's glucose on the same scale, with time in range, carbs and insulin">
  <img src="docs/screenshots/admin-ranges-phone.png" width="200" alt="Admin: glucose units and ranges">
</p>

[<img src="docs/screenshots/statistics-desktop.png" width="420" alt="Statistics on a desktop: 14 days of figures, time in ranges, events, a typical day, and each day">](docs/screenshots/statistics-desktop.png)

## What it does

- **Timeline**: the current glucose and its trend; the loop's status (IOB, COB, last
  loop run, reservoir, pump and phone battery); a graph of 3 hours to 7 days with carbs,
  boluses, the basal rate and the loop's forecast curves. Tap the graph to read any
  moment.
- **Days**: each day small, all on the same scale, with time in range, carbs and
  insulin.
- **Statistics**: 7 to 90 days: time in ranges, average, GMI, variation, highs and lows,
  a typical day, and each day's insulin and carbs.
- **Admin**: the unit (mg/dL or mmol/L), the glucose ranges, the forecast curves and the
  alarms, the same for every browser; the AAPS profile in use (read only: change it in
  AAPS); a log of every change.
- **Alarms** on the AAPS phones, as Nightscout sends them.
- **Clients**: AAPS uploads and follows with NSClient v3; xDrip+ follows with
  Nightscout Follow.

Every page needs a login.

## Try it

Needs Go 1.26 or newer.

```
./make-demo.sh                          # a year of made-up data, ending now
./sucrose serve -db demo.db -dev-user alice
```

Open http://127.0.0.1:8080/. `-dev-user alice` logs every request in as `alice`, for
trying only. The demo has the web user `alice` (password `demo-sucrose-1`) and the API
users `phone` (uploader) and `parent` (follower), whose tokens the script prints.

The data ends when it is made, so after about 15 minutes the Timeline shows a "no
data" alarm. Make it again with `./make-demo.sh -f`.

## Set up a server

sucrose runs on Linux as a systemd service behind Caddy, which does HTTPS. Build the
binary on any computer with Go:

```
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o sucrose-linux-amd64 ./cmd/sucrose
```

The files in `deploy/` are samples: `Caddyfile`, `sucrose.service`,
`sucrose-backup.service` / `.timer` (every night at 03:30) and `sucrose-prune.service` /
`.timer` (the 1st of each month at 03:00). Replace `sucrose.example.org` with your host
name and `Europe/Berlin` with your time zone. Then, on the server (Debian or Ubuntu):

1. Point your host name's DNS (`A`, and `AAAA` for IPv6) at the server. Open only ports
   22, 80 and 443.
2. Install Caddy from its own package repository (caddyserver.com/docs/install).
3. Install sucrose and its units:
   ```
   useradd --system --home /var/lib/sucrose --shell /usr/sbin/nologin sucrose
   install -D -m 755 sucrose-linux-amd64 /opt/sucrose/sucrose
   cp sucrose.service sucrose-backup.* sucrose-prune.* /etc/systemd/system/
   systemctl daemon-reload
   systemctl enable --now sucrose sucrose-backup.timer sucrose-prune.timer
   ```
4. Let Caddy reach sucrose's socket, and give it the Caddyfile (Caddy gets the HTTPS
   certificate itself):
   ```
   usermod -aG sucrose caddy
   cp Caddyfile /etc/caddy/Caddyfile
   systemctl restart caddy     # restart, not reload: the new group needs it
   ```
5. Add your web login and the phones (next sections), always as the `sucrose` user:
   ```
   sudo -u sucrose /opt/sucrose/sucrose webuser add -db /var/lib/sucrose/sucrose.db NAME
   sudo -u sucrose /opt/sucrose/sucrose apiuser add -db /var/lib/sucrose/sucrose.db phone uploader
   ```

The service runs `sucrose serve -db /var/lib/sucrose/sucrose.db -addr
unix:/run/sucrose/sucrose.sock`.

**Updating:** copy the new binary over `/opt/sucrose/sucrose`, then `systemctl restart
sucrose`. Database changes are applied when it starts.

## Web logins

The logins of the web page (`webuser`; `user` also works):

| Command | Effect |
|---|---|
| `sucrose webuser add -db FILE NAME` | add a web user, or change its password; the password is read from stdin, at least 10 characters (a weak one gets a warning) |
| `sucrose webuser delete -db FILE NAME` | remove a web user; a running server notices at once |

Wrong passwords slow down the address they come from: 1 s after the first, then 2, 4,
8 … s, at most 5 minutes. They are forgotten 30 minutes after the last failure. A login
already made, and the phones' uploads, are never slowed down. Each failure is logged
with the address and user name, never the password. (Wrong API tokens slow down only
guesses at that token's API user.)

## Connect the phones

### API users

AAPS and xDrip+ log in with an access token. Give each device its own API user
(`apiuser`; `subject` also works, Nightscout's word for it):

| Command | Effect |
|---|---|
| `sucrose apiuser add -db FILE NAME uploader` | the master phone (AAPS uploading): may do everything |
| `sucrose apiuser add -db FILE NAME follower` | AAPS or xDrip+ following: reads everything, uses client control |
| `sucrose apiuser list -db FILE` | names and roles |
| `sucrose apiuser token -db FILE NAME` | a new token for a lost or leaked one; the old one stops working |
| `sucrose apiuser delete -db FILE NAME` | remove a device; it is locked out at once |

`add` and `token` print the access token (`name-0123456789abcdef`) **once**. sucrose
keeps only a hash of it.

### The AAPS master phone

Add an `uploader` API user. In AAPS, choose NSClient v3 and enter the URL
(`https://sucrose.example.org`) and the access token.

### AAPS followers and client control

Add a `follower` API user for each follower phone and enter its token in that phone's
AAPS (NSClient v3). Followers get every change at once over a socket (`/socket.io/`,
long-polling upgraded to a websocket; Caddy passes both through).

To let a follower send commands to the master (client control), pair the two phones
**by PIN** in AAPS. AAPS's QR-code set-up is not supported yet: it needs the master to
create tokens on the server. How it works: [docs/client-control.md](docs/client-control.md).

### xDrip+

xDrip+ (Nightscout Follow) uses the older API v1 and puts its credential in the URL:
`https://CREDENTIAL@sucrose.example.org/`. Use a **follower token** as the credential:
it can only read, and you can replace or remove it on its own.

```
sucrose apiuser add -db FILE parent_xdrip follower
# in xDrip+: Nightscout Follow URL = https://parent_xdr-0123456789abcdef@sucrose.example.org/
```

The token starts with the name, cut to 10 characters and in lower case, as in
Nightscout: `parent_xdrip` gets `parent_xdr-…`.

xDrip+ also works with a v1 secret, like Nightscout's API_SECRET (but in sucrose it can
only read). The secret is read from stdin and needs at least 12 characters; a weak one
gets a warning.

| Command | Effect |
|---|---|
| `sucrose set-secret -db FILE` | set or replace the v1 secret (type it, then Enter) |
| `sucrose clear-secret -db FILE` | remove it |

### Alarms

sucrose sends alarms to the AAPS phones as Nightscout does, over its `/alarm` socket:

- urgent low, low, high and urgent high, from the ranges on the Admin page;
- no data for 15 or 30 minutes;
- from the loop's status: no loop run for 30 or 60 minutes, reservoir below 10 or 5 U,
  pump or phone battery below 30 or 20% (the phone's not while it charges).

Each can be switched off on the Admin page; a change applies at once. On each phone,
switch on "notifications from Nightscout alarms" in AAPS's NSClient settings. A snooze
on one phone silences the alarm on every phone and is written to the Admin log. The
Timeline shows the alarms in force as a banner. Background: [docs/alarms.md](docs/alarms.md).

## Backup and old data

| Command | Effect |
|---|---|
| `sucrose backup -db FILE -dir FOLDER [-keep 14]` | a checked copy of the database, also while the server runs; the newest 14 are kept; folder and files readable by their owner only |
| `sucrose prune -db FILE [-devicestatus-days 30] [-deleted-days 90] [-days 0]` | removes device status after 30 days and deleted documents after 90 days; `-days N` also removes entries and treatments older than N days; profiles, food and settings are kept; one log entry per run |

Each backup is one complete database file, named by the server's local date and time:
`sucrose-YYYYMMDD-HHMM.db`, for example `sucrose-20261231-0330.db`. A backup is first
written under a hidden temporary name and renamed only once it has been checked, so a
file with that name is always a good copy. The sample timer writes one a night to
`/var/lib/sucrose/backups`.

Copy the backups off the server yourself: sucrose makes no outgoing connections.

**Restoring:**
1. `systemctl stop sucrose`.
2. In `/var/lib/sucrose`, move `sucrose.db` aside and remove `sucrose.db-wal` and
   `sucrose.db-shm`.
3. Copy the backup you want (say `backups/sucrose-20261231-0330.db`) to `sucrose.db`,
   owned by `sucrose`, mode 600.
4. `systemctl start sucrose`. The phones upload what they still have.

## Development

```
go test ./...
CGO_ENABLED=0 go build ./cmd/sucrose
./sucrose serve -db dev.db -dev-user alice
```

Open http://127.0.0.1:8080/. Ctrl-C stops the server cleanly. To try the real login
instead, add a web user and leave out `-dev-user`:

```
./sucrose webuser add -db dev.db alice        # type the password, then Enter
./sucrose serve -db dev.db
```

`./sucrose` alone lists every command; `./sucrose COMMAND -h` explains one and its
options. Every command needs `-db FILE`. Only `serve` creates the database; the others
refuse a file that does not exist, so a typo cannot make a second, empty database.

To try the API on `demo.db`, `source ./starter.sh`: it starts the server and sets
tokens and JWTs in your shell. Then `./demo-forecast.sh` uploads a forecast, which the
Timeline draws for 15 minutes.

Working on the code, by hand or with an AI agent: read [AGENTS.md](AGENTS.md) first.

## License

    sucrose - a small Nightscout-compatible server for one person's diabetes data
    Copyright (C) 2026 the sucrose contributors

    This program is free software: you can redistribute it and/or modify
    it under the terms of the GNU Affero General Public License as published
    by the Free Software Foundation, either version 3 of the License, or
    (at your option) any later version.

    This program is distributed in the hope that it will be useful,
    but WITHOUT ANY WARRANTY; without even the implied warranty of
    MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
    GNU Affero General Public License for more details.

    You should have received a copy of the GNU Affero General Public License
    along with this program.  If not, see <https://www.gnu.org/licenses/>.

The full text is in [LICENSE](LICENSE). It is the same license as Nightscout's and
AndroidAPS's (AGPL-3.0-or-later). If you run a changed version for other people, the
AGPL asks you to offer them its source.

sucrose includes uPlot (MIT, `web/static/uPlot-LICENSE.txt`) and Go modules under BSD,
MIT and ISC licenses (see `go.mod`); all allow this.
