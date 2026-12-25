# ductdash

A small self-hosted homepage with uptime monitoring, in a single Go binary.

- **Homepage** (`/`): cards that open your links.
- **Monitoring** (`/status`): HTTP(S) and gRPC probes, incidents, and alerts in Telegram, Discord, and Slack.

All data lives in one SQLite file, and everything is configured in the built-in admin panel.

## Getting started

```sh
CGO_ENABLED=0 go build ./cmd/ductdash
export DUCTDASH_DATA=./data     # holds the ductdash.db database and custom icons
./ductdash import backup.yaml    # --mode=merge (default) or replace
./ductdash serve                 # http://localhost:8080; -dev reads templates from disk
./ductdash export > backup.yaml
```

Example settings files: `internal/web/testdata/mockup.yaml` (cards) and `internal/web/testdata/status.yaml` (probes).

## Monitoring

Probes start together with `serve`. Open pages receive status changes over SSE (`/events`). Statuses are stored in the database and restored after a restart.

For each probe, `/status` shows uptime over 24 hours, 7 days, and 30 days, average and p95 response times, incidents, and the certificate and domain expiry dates. Click a probe's name to see its latest checks. The same data is available to scripts as JSON at `/api/v1/status`.

For a quick check, `/health` returns the overall state without a password and without probe names or addresses:

```json
{"status":"down","probes":{"total":13,"up":10,"degraded":0,"down":1,"paused":1,"unknown":1}}
```

`status` is `ok`, `degraded` (some probes are slow), or `down` (at least one probe is down). The HTTP code is 200 in all three cases. If Ductdash itself is not working, the code is 503 and `status` is `error`. `/healthz` checks only Ductdash itself and ignores the probes, so use it for container health checks.

Probes can be grouped into blocks. Create blocks under "Probes" in the admin panel, then drag probes within and between them, or use the arrows to move probes and whole blocks; `/status` shows the same order. Blocks only affect how probes are shown: who gets notified is set by the probe's notification groups. In YAML, `probe_blocks` lists the blocks in order, and a probe's `block` field names its block.

Domain expiry checks are turned on in the probe form, under "Advanced". Once a day, the service queries the registry over RDAP or WHOIS. IP addresses and local names are never sent out. Old data is deleted hourly according to the retention periods in "Settings".

## Installing on a server

### Docker, built from source

```sh
mkdir -p data && sudo chown -R 65532:65532 data   # the container runs as nonroot (uid 65532)
VERSION=$(git describe --tags --always --dirty) docker compose up -d --build   # http://localhost:8080
```

If a channel uses `env:DUCTDASH_TG_URL`, put that variable in an `.env` file next to `compose.yaml`. `docker compose ps` shows the container's health, which `ductdash healthcheck` checks every 30 seconds.

### Docker image from ghcr.io

The server needs neither the source code nor Go. The image is built for `linux/amd64`, `linux/arm64`, and `linux/arm/v7`; there is no 32-bit x86 image. In an empty directory, create `compose.yaml`:

```yaml
services:
  ductdash:
    image: ghcr.io/hoskeowl/ductdash:latest   # or a fixed version, for example :v0.7.0
    restart: unless-stopped
    ports: ["8080:8080"]
    volumes: ["./data:/data"]
    environment:
      DUCTDASH_TG_URL: ${DUCTDASH_TG_URL:-}
      DUCTDASH_LANG: ${DUCTDASH_LANG:-}
      GOMEMLIMIT: 40MiB
    mem_limit: 64m
    healthcheck:
      test: ["CMD", "/ductdash", "healthcheck"]
      interval: 30s
```

Then start it:

```sh
mkdir -p data && sudo chown -R 65532:65532 data   # without this the container cannot open the database
docker compose up -d                              # http://localhost:8080
```

While the package is private, log in once before the first start. The password is a GitHub personal access token (classic) with the `read:packages` scope:

```sh
docker login ghcr.io -u YOUR_GITHUB_USERNAME
```

To update, make a backup, then pull the new image and recreate the container. If `compose.yaml` names a fixed version, change it there first.

```sh
docker compose exec ductdash /ductdash backup /data/before-update.zip
docker compose pull && docker compose up -d
```

### systemd

```sh
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(git describe --tags --always --dirty)" -o ductdash ./cmd/ductdash
sudo install -m 755 ductdash /usr/local/bin/
sudo install -m 644 deploy/ductdash.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now ductdash
```

The database is stored in `/var/lib/ductdash`. Environment variables, including `DUCTDASH_TG_URL=...`, can go in `/etc/ductdash/env`.

### Desktop launcher

On Linux, a menu entry with the Ductdash icon runs the server in a terminal window and keeps its data in `~/.local/share/ductdash`. Linux executables cannot carry an icon of their own, so the launcher provides it. It expects the `ductdash` binary in `PATH`.

```sh
install -Dm 644 deploy/ductdash.desktop ~/.local/share/applications/ductdash.desktop
install -Dm 644 internal/web/static/favicon.svg ~/.local/share/icons/hicolor/scalable/apps/ductdash.svg
```

### Version

The version comes from the git tag and is set at build time by the commands above. `ductdash version` prints it, and it also appears in the startup log and at the bottom of the admin panel. A build between tags shows the last tag plus the commit, and a Docker build without `VERSION` shows `dev`.

To release a new version, tag the commit, then build and publish the image for all platforms:

```sh
git tag -a vX.Y.Z -m "vX.Y.Z"
git push origin vX.Y.Z
docker buildx build --platform linux/amd64,linux/arm64,linux/arm/v7 --build-arg VERSION=vX.Y.Z \
    -t ghcr.io/hoskeowl/ductdash:vX.Y.Z -t ghcr.io/hoskeowl/ductdash:latest --push .
```

### Backup and restore

Backups are taken without stopping the server. A `.zip` file contains the database and custom icons; any other file name gives you the database only. You can also download the archive from the admin panel, under "Import and backup". A backup may contain channel tokens, so store it as carefully as a password.

```sh
docker compose exec ductdash /ductdash backup /data/backup.zip                    # Docker: the file appears in ./data
sudo DUCTDASH_DATA=/var/lib/ductdash ductdash backup /root/ductdash-backup.zip   # systemd
```

To restore on a new server, unpack the archive into an empty data directory before the first start: `unzip backup.zip -d data`. With Docker, run the `chown` command from the Docker sections again afterwards.

### Memory usage

The target is 15–40 MB with 30 probes. Measured on 18 December 2026 on linux/amd64 with a 60-second interval and 10 days of history in the database. Of the 30 probes, 24 HTTP(S) and 5 gRPC probes were succeeding and one HTTP probe was down. A client stayed connected to the live update stream for the whole hour, and the other pages were opened in both the desktop and mobile layouts.

| Setup | After start | After one hour | Peak |
| --- | --- | --- | --- |
| Binary under systemd | 27 MB | 38 MB | 44 MB |
| Docker | 34 MB | 40 MB | 45 MB |

These figures are the process RSS. About half of it is the executable itself, which the system can evict when memory runs low. After an hour, the process sits at the upper end of the target; it briefly went above it during a backup. Both the container and the systemd unit are limited to 64 MB.

## Admin panel

Use `/admin` to manage cards and their icons, probes, notifications, and settings, to import settings with a preview of the changes, and to download backups. Saved changes apply immediately, with no restart.

Without a password, anyone on your network can open the admin panel. Set one on the "Settings" page, or with `DUCTDASH_ADMIN_PASSWORD` on the first start. After that the variable has no effect, and the password is changed in the admin panel.

By default, the homepage and monitoring are open to anyone on your network. To close them, set a viewing password on the same page, after the admin password. The viewing password lets people open links and view monitoring, but not change anything. The admin password opens everything, so an admin signs in only once. With a viewing password set, `/api/v1/status` also requires a sign-in, while `/health` and `/healthz` stay open. After Ductdash restarts, everyone has to sign in again.

## Languages

The site is available in English, Chinese, Hindi, Spanish, French, Arabic, Bengali, Portuguese, and Russian. Choose the language in the admin panel under "Settings"; it applies at once to everyone who opens the site. Until a language is chosen there, the site uses the one from the `DUCTDASH_LANG` environment variable (for example `ru`), and without that variable, English. Notifications are sent in the same language. Logs and the command line are always in English.

To add a language, you do not need to change or rebuild Ductdash:

1. Copy one of the files from [internal/i18n/locales](internal/i18n/locales), such as `es.json`, to the `locales` directory inside the data directory. Name it after the language code: `./data/locales/it.json`.
2. Set `name` to the language's own name, then translate the months, the weekdays, and the text to the right of each key in `messages`. Keep placeholders like `{name}` as they are. Text that depends on a number has one form for each [plural category](https://www.unicode.org/cldr/charts/latest/supplemental/language_plural_rules.html) of the language, and `other` is required. For a right-to-left language, add `"dir": "rtl"`.
3. Restart Ductdash. The language appears in the settings.

Text missing from the file is shown in English. A file with the code of a built-in language replaces that language. A file with an error is skipped, and the reason is written to the log.

## Telegram notifications

1. In the admin panel, open "Notifications" and choose "Add channel".
2. Enter the bot token from @BotFather.
3. Click "Find chatId", send your bot a message, and pick the chat from the list.

You can also use an environment variable, which keeps the token out of the database and backups:

```sh
export DUCTDASH_TG_URL='telegram://TOKEN@telegram?chats=123456789'
```

In the YAML file, add a channel with `url: env:DUCTDASH_TG_URL`, add a group that uses this channel, and list the group in the probe's `notify` field. For a full example with quiet hours and reminders, see `internal/yamlio/testdata/full.yaml`.

## Discord and Slack notifications

1. Create a webhook for the channel:
   - Discord: channel settings → "Integrations" → "Webhooks" → "New Webhook" → "Copy Webhook URL".
   - Slack: at [api.slack.com/apps](https://api.slack.com/apps), open or create an app, turn on "Incoming Webhooks", click "Add New Webhook to Workspace", and copy the URL.
2. In the Ductdash admin panel, open "Notifications", choose "Add channel", select Discord or Slack, and paste the URL.
3. Save the channel, click "Send test", and select the channel in a notification group.

A webhook URL is a secret, just like a bot token: anyone who has it can write to the channel. To keep it out of the database and backups, put it in an environment variable and enter `env:NAME` under "Other address" or in the YAML file:

```sh
export DUCTDASH_DISCORD_URL='https://discord.com/api/webhooks/ID/TOKEN'
export DUCTDASH_SLACK_URL='https://hooks.slack.com/services/T…/B…/…'
```

With Docker Compose, also list the variable under `environment` in `compose.yaml`. To write to a Discord thread, add `?thread_id=ID` to the URL.

During quiet hours, Discord messages arrive without a notification sound, as in Telegram. Slack has no silent messages, so they arrive there as usual; so when you select a Slack channel in a group, the form switches quiet hours to the morning digest. You can still switch back.

## After changing channels

After importing from the command line, restart `serve`. Imports made in the admin panel apply immediately. If a channel stops working, a banner appears on `/status`, and the reason is written to the log without the token.
