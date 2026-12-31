# sucrose

A small, fast Nightscout-compatible server for one person's diabetes data: AAPS
uploads to it, AAPS and xDrip+ followers read from it, and a web page shows graphs.
One static Go binary and one SQLite file.\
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

## Screenshots

Made-up demo data. Top images simulating a phone screen, bottom image a desktop
browser. Only one dark image is shown, but a dark theme applies to all pages.

<p>
  <img src="docs/screenshots/timeline-phone.png" width="200" alt="Timeline on a phone: current glucose, loop status, the last 8 hours and the forecast curves">
  <img src="docs/screenshots/timeline-phone-dark.png" width="200" alt="The same Timeline in dark mode">
  <img src="docs/screenshots/days-phone.png" width="200" alt="Days: each day's glucose on the same scale, with time in range">
  <img src="docs/screenshots/admin-ranges-phone.png" width="200" alt="Admin: glucose units and ranges">
</p>

[<img src="docs/screenshots/statistics-desktop.png" width="420" alt="Statistics on a desktop: 30 days of figures, time in ranges, events, a typical day, and each day">](docs/screenshots/statistics-desktop.png)

## Build

Needs Go 1.26 or newer.

```
go test ./...
CGO_ENABLED=0 go build ./cmd/sucrose
```

## Commands

`./sucrose` alone lists every command; `./sucrose COMMAND -h` explains one and its
options (for example `./sucrose backup -h`). Every command needs `-db FILE`. Only
`serve` creates the database if it does not exist; the others refuse a path that does not exist, so a
typo cannot make a second, empty database. The sections below show the commands in
use.

## Run (development)

```
./sucrose serve -db dev.db -addr 127.0.0.1:8080 -dev-user alice
```

Open http://127.0.0.1:8080/. `-dev-user` treats every request as logged in as that
user; it is for development only. Ctrl-C stops the server cleanly. To try the real
login instead, add a web user and leave out `-dev-user`:

```
./sucrose webuser add -db dev.db alice        # type the password, then Enter
./sucrose serve -db dev.db -addr 127.0.0.1:8080
```

## Try it with demo data

```
./make-demo.sh                          # a year of made-up data, ending now (needs Go)
./sucrose serve -db demo.db -dev-user demo
```

Open http://127.0.0.1:8080/. The demo has the web user `demo` (password
`demo-sucrose-1`) and the API users `phone` (uploader) and `parent` (follower), whose
tokens the script prints. The data ends when it is made, so after about 15 minutes the
Timeline shows a "no data" alarm: make it again with `./make-demo.sh -f`.

To see the forecast (only one from the last 15 minutes is drawn): `source ./starter.sh`,
then `./demo-forecast.sh`.

## The web page

`/` shows the Timeline: the current glucose with its trend, a graph of the last
hours (3 h to 7 days) with carbs, boluses and the basal rate, the loop's forecast curves after "now",
and the loop's status (IOB, COB, pump, phone). Days shows each day small; Statistics
the figures of 7 to 90 days. `/admin` sets, the same for every browser: the unit
(mg/dL or mmol/L), the glucose ranges (very low, low, high, very high, and the target
line on the graphs), which forecast curves to draw in which colors, and which alarms
to send; it shows the AAPS profile in use (read only; change it in AAPS) and the log
of every change. Every page needs the login.

## Web users

The logins of the web page (`webuser`; `user` also works).

| Command | Effect |
|---|---|
| `sucrose webuser add -db FILE NAME` | add a web user, or change its password; password from stdin, at least 10 characters (a weak one gets a warning) |
| `sucrose webuser delete -db FILE NAME` | remove a web user; a running server notices at once |

Wrong passwords slow down the address they come from (wrong API tokens slow down only
guesses at that token's API user): 1 s after the first, then 2, 4, 8 … s, at most 5
minutes, forgotten 30 minutes after the last failure. While it has to wait, the browser
or app gets "Too many failed logins, try again in N s". A login you already made, and
the JWTs the phones use for their uploads, are never slowed down. Each failure is
logged (address and user name, never the password).

## API users: phones and followers

AAPS and xDrip+ log in with an access token. Give each device its own API user
(`apiuser`; `subject` also works, Nightscout's word for it):

| Command | Effect |
|---|---|
| `sucrose apiuser add -db FILE NAME uploader` | the master phone (AAPS uploading): may do everything |
| `sucrose apiuser add -db FILE NAME follower` | AAPS or xDrip+ following: reads everything, uses client control |
| `sucrose apiuser list -db FILE` | names and roles |
| `sucrose apiuser token -db FILE NAME` | a new token for a lost or leaked one; the old one stops working |
| `sucrose apiuser delete -db FILE NAME` | remove a device; it is locked out at once |

`add` and `token` print the access token (`name-0123456789abcdef`) **once**; sucrose
keeps only a hash of it. Enter it in AAPS (NSClient v3: URL and access token).

### AAPS as a follower, and client control

Give the follower phone its own API user (`sucrose apiuser add -db FILE NAME follower`)
and enter its token in that phone's AAPS (NSClient v3). Followers get every change at
once over a socket (`/socket.io/`, long-polling upgraded to a websocket; Caddy passes
both through). To let the follower send commands (client control), pair it with the
master phone **by PIN** in AAPS. AAPS's QR-code set-up is not supported yet: it needs
the master to create tokens on the server.

### xDrip+ as a follower

xDrip+ (Nightscout Follow) uses the older API v1 and puts its credential in the URL:
`https://CREDENTIAL@sucrose.example.org/`. Use a **follower token** as the credential:
it can only read, and you can replace or remove it on its own.

```
sucrose apiuser add -db FILE parent_xdrip follower
# in xDrip+: Nightscout Follow URL = https://parent_xdr-0123456789abcdef@sucrose.example.org/
```

The token starts with the name, cut to 10 characters and in lower case, as in
Nightscout: `parent_xdrip` gets `parent_xdr-…`.

xDrip+ also works with a v1 secret, like Nightscout's API_SECRET (but it can only read
in sucrose). The secret is read from stdin, needs at least 12 characters, and a weak
one gets a warning:

| Command | Effect |
|---|---|
| `sucrose set-secret -db FILE` | set or replace the v1 secret (type it, then Enter) |
| `sucrose clear-secret -db FILE` | remove it |

## Alarms

sucrose sends alarms to AAPS phones as Nightscout does, over its `/alarm` socket:
urgent low, low, high and urgent high (from the ranges), no data for 15 or 30 minutes,
and from the loop's device status: no loop run for 30 or 60 minutes, reservoir below 10
or 5 U, pump or phone battery below 30 or 20% (the phone's not while it charges). Each
can be switched off on the Admin page; a change applies at once. On the phone, switch on
"notifications from Nightscout alarms" in AAPS's NSClient settings. A snooze on one
phone silences the alarm on every phone and is written to the Admin log; the Timeline
shows the alarms in force as a banner. Background: [docs/alarms.md](docs/alarms.md).

## Run (production)

sucrose runs as a systemd service behind Caddy and listens on a Unix socket:

```
sucrose serve -db /var/lib/sucrose/sucrose.db -addr unix:/run/sucrose/sucrose.sock
```

The files in `deploy/` are samples: `Caddyfile`, `sucrose.service`,
`sucrose-backup.service` / `.timer` (every night at 03:30) and `sucrose-prune.service` /
`.timer` (the 1st of each month at 03:00). Replace `sucrose.example.org` with your host
name and `Europe/Berlin` with your time zone. On a Linux server (Debian or Ubuntu):

1. Point your host name's DNS (`A`, and `AAAA` for IPv6) at the server; open only ports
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
4. Let Caddy reach the socket, and give it the Caddyfile (it gets the HTTPS
   certificate itself):
   ```
   usermod -aG sucrose caddy
   cp Caddyfile /etc/caddy/Caddyfile
   systemctl restart caddy     # restart, not reload: the new group needs it
   ```
5. Add your web login and the phones, always as the `sucrose` user:
   ```
   sudo -u sucrose /opt/sucrose/sucrose webuser add -db /var/lib/sucrose/sucrose.db NAME
   sudo -u sucrose /opt/sucrose/sucrose apiuser add -db /var/lib/sucrose/sucrose.db phone uploader
   ```

Updating: copy the new binary over `/opt/sucrose/sucrose` and `systemctl restart
sucrose`; database changes are applied when it starts.

## Backup and old data

| Command | Effect |
|---|---|
| `sucrose backup -db FILE -dir FOLDER [-keep 14]` | a checked copy of the database, also while the server runs; the newest 14 are kept; folder and files readable by their owner only |
| `sucrose prune -db FILE [-devicestatus-days 30] [-deleted-days 90] [-days 0]` | removes device status after 30 days and deleted documents after 90 days; `-days N` also removes entries and treatments older than N days; profiles, food and settings are kept; one log entry per run |

Copy the backups off the server yourself (sucrose makes no outgoing connections).
Restoring: `systemctl stop sucrose`; in `/var/lib/sucrose`, move `sucrose.db` aside and
remove `sucrose.db-wal` and `sucrose.db-shm`; copy the backup to `sucrose.db` (owned by
`sucrose`, mode 600); `systemctl start sucrose`. The phones upload what they still have.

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

The full text is in [LICENSE](LICENSE); it is the same license as Nightscout's and
AndroidAPS's (AGPL-3.0-or-later). If you run a changed version for other people,
the AGPL asks you to offer them its source.

sucrose includes uPlot (MIT, `web/static/uPlot-LICENSE.txt`) and Go modules under
BSD, MIT and ISC licenses (see `go.mod`); all allow this.

sucrose is not a medical device. Check your pump or CGM app before acting on a
number.
