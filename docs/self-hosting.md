# Self-hosting

Meal Planner runs as one program with one SQLite file and optional Telegram, SMTP, and model-provider
secrets. Household data stays in the SQLite file on the machine you run it on. Optional integrations
can send data to Telegram, SMTP email servers, and configured model providers.

This guide covers the web UI and HTTP listener enabled by `-web-addr`, the optional Telegram bot,
magic-link email delivery, and deployment or household model providers.

## Prerequisites

- **Go 1.27.1 or newer** to build the program. [`go.mod`](../go.mod) pins the version.
- **No C compiler.** The SQLite driver is pure Go, so `CGO_ENABLED=0` builds a single static
  binary. CI builds and tests the project that way.
- **No database server.** SQLite is built into the binary.
- **Outbound HTTPS to `api.telegram.org`**, only if you run the Telegram bot. The bot uses long
  polling, so you need no public URL, inbound port, domain name, or TLS certificate.
- **A Telegram bot token** from [@BotFather](https://t.me/BotFather), only if you run the bot.

## Build

```bash
CGO_ENABLED=0 go build -o meal-planner ./cmd/meal-planner
```

Copy the `meal-planner` binary to the machine that will run it, such as `/usr/local/bin`. You can
cross-compile for another platform with `GOOS` and `GOARCH`, for example `GOOS=linux GOARCH=arm64`
for a Raspberry Pi.

## Configuration

The program takes flags and environment variables. It reads no configuration file.

| Setting | Purpose | Default |
| --- | --- | --- |
| `-db PATH` | SQLite database file | `meal-planner.db` in the working directory |
| `-web-addr ADDR` | Address to serve the web chat UI (e.g. `:8080`; disabled when empty) | unset |
| `TELEGRAM_BOT_TOKEN` | Bot token itself | unset |
| `TELEGRAM_BOT_TOKEN_FILE` | Path to a file containing the bot token | unset |
| `SMTP_HOST` | Hostname or IP of the SMTP server for magic-link sign-in emails | unset |
| `SMTP_PORT` | SMTP server port (`1..65535`) | `587` |
| `SMTP_FROM` | Sender email address (required when `SMTP_HOST` is set) | unset |
| `SMTP_USERNAME` | Optional SMTP authentication username | unset |
| `SMTP_PASSWORD` | Direct SMTP password (convenient for local development) | unset |
| `SMTP_PASSWORD_FILE` | Path to a file containing the SMTP password (**recommended** for self-hosting) | unset |
| `SMTP_TLS_MODE` | TLS mode: `starttls`, `tls`, or `none` | `starttls` |
| `MODEL_PROVIDER_BASE_URL` | Deployment model-provider API root, such as `https://api.openai.com/v1` | unset |
| `MODEL_PROVIDER_MODEL` | Deployment model name | unset |
| `MODEL_PROVIDER_API_KEY` | Deployment API key itself | unset |
| `MODEL_PROVIDER_API_KEY_FILE` | Path to a file containing the deployment API key | unset |

Set at most one of each `*_FILE` secret pair (`TELEGRAM_BOT_TOKEN` / `TELEGRAM_BOT_TOKEN_FILE`,
`SMTP_PASSWORD` / `SMTP_PASSWORD_FILE`, and `MODEL_PROVIDER_API_KEY` /
`MODEL_PROVIDER_API_KEY_FILE`). The program writes its log to standard error.

### SMTP email delivery for magic-link sign-in

When `-web-addr` is enabled and no `SMTP_*` environment variables are set, Meal Planner falls back
to logging magic-link sign-in URLs to standard error (`web.LoggingMagicLinkSender`).

To deliver sign-in links by email, set `SMTP_HOST` and `SMTP_FROM` (and optional authentication and
TLS settings):

- **`SMTP_TLS_MODE=starttls`** (default, typically port `587`): connects in plaintext and requires
  the server to advertise `STARTTLS` before upgrading to TLS 1.2+. If the server does not advertise
  `STARTTLS`, delivery fails rather than downgrading to plaintext.
- **`SMTP_TLS_MODE=tls`** (typically port `465`): connects directly over implicit TLS 1.2+.
- **`SMTP_TLS_MODE=none`**: connects in plaintext without TLS, intended only for local development
  relays.

If any `SMTP_*` variable is set with an incomplete or invalid configuration (for example,
`SMTP_FROM` without `SMTP_HOST`, `SMTP_USERNAME` without a password, both `SMTP_PASSWORD` and
`SMTP_PASSWORD_FILE` set, an unreadable or empty `SMTP_PASSWORD_FILE`, an out-of-range `SMTP_PORT`,
or an unknown `SMTP_TLS_MODE`), the program fails fast at startup with status 1 instead of silently
falling back to logging links.

Store the SMTP password in a file and point `SMTP_PASSWORD_FILE` at it (using systemd credentials,
Docker/Kubernetes secrets, or a `chmod 600` file). Surrounding whitespace, including a trailing
newline, is trimmed. The password and magic-link URLs are never written to the SMTP sender's logs
or error messages.

## Storage

### One file holds all household data

The `-db` file holds every household, member, preference, attendance record, draft dinner, and
login record. Back up this file and you have backed up the application. The program also needs no
other writable directory.

A relative `-db` path is resolved against the working directory, so a service manager that starts
the program somewhere else creates a second, empty database without warning. **Always pass an
absolute path in a service.**

### Create the directory first

The program creates the database file, but not its parent directory. If the directory is missing,
it exits with `apply schema: unable to open database file (14)`. Create the directory and give
the user that runs the program write access to it. SQLite writes a temporary `-journal` file next
to the database during each write, so the program needs write access to the directory, not only
to the file.

### Keep the file private

The database holds private household data, such as allergies and who is home on which nights.
It also holds hashes of login and Telegram linking codes. The program creates the file with the
permissions your umask allows, which is usually readable by every user on the machine. Run the
program with `umask 077`, or `UMask=0077` under systemd, so only its own user can read the file.
For a file you already have, run `chmod 600` on it.

### The schema upgrades itself

Every start applies the current schema. This creates the tables in a new file and adds new tables,
indexes, and rules to an existing one. You do not run a separate migration step after an upgrade,
but **back up the file before upgrading**, because the schema can change existing data. For
example, one upgrade deletes login links that break newer rules, which only forces those members
to request a new link.

### Back up while running or while stopped

Use SQLite's online backup, which copies a consistent snapshot even while the program is writing:

```bash
sqlite3 /var/lib/meal-planner/meal-planner.db ".backup '/backups/meal-planner-$(date +%F).db'"
```

Alternatively, stop the program and copy the database file. Don't copy the file while the
program runs: a copy taken during a write can be corrupt. Backups contain the same private data as
the database, so store them with the same restricted permissions.

To restore, stop the program, replace the database file with the backup, and start it again.

### Run one copy at a time

Run one process per database file. Telegram also allows only one process to poll with a bot
token. If a second copy polls, Telegram reports a conflict, and the program exits with an
explanation instead of retrying.

## Secrets

### The Telegram bot token

The token lets anyone who has it read and send messages as your bot. The program reads it at
startup, keeps it in memory, and never writes it to the database or the log. Keep it out of
committed files, shell history, and process listings.

The program reads the token from one of these two variables:

- `TELEGRAM_BOT_TOKEN_FILE` names a file that contains the token. **Use this one.** It works
  with systemd credentials, Docker and Kubernetes secrets, and plain files with `chmod 600`, and
  it keeps the token out of the program's environment, which other tools and child processes can
  see.
- `TELEGRAM_BOT_TOKEN` holds the token itself. This is fine for trying the program out in your
  own shell.

The program trims whitespace around the token, so a trailing newline in the file is fine.

### What happens for each token setting

| Token setting | Result |
| --- | --- |
| Neither variable set | Initializes the database, logs `telegram bot not started`, exits with status 0 |
| File exists but is empty | Same as neither set |
| Both variables set | Exits with status 1 |
| File does not exist or cannot be read | Exits with status 1 |
| Telegram rejects the token | Exits with status 1, saying the token was rejected |
| Valid token | Logs `telegram bot connected: @yourbot` and runs until stopped |

An unset token exits with status 0 on purpose, so a service manager that restarts on failure
doesn't restart the program in a loop. To confirm the bot works, message it `/ping` and it replies
`pong`.

To rotate the token, revoke it in @BotFather, write the new token to the secret file, and restart
the program.

### Deployment model provider

When `-web-addr` is enabled, the web UI can use an OpenAI-compatible deployment default. Set all
three of `MODEL_PROVIDER_BASE_URL`, `MODEL_PROVIDER_MODEL`, and exactly one of
`MODEL_PROVIDER_API_KEY` or `MODEL_PROVIDER_API_KEY_FILE`. The provider is optional; with no
provider configured, the web application remains available but model-backed chat is unavailable
until the deployment or a household supplies a valid provider.

The key itself is never read into the database. A stored household provider may use
`env:NAME` or `file:/absolute/path` as an API-key reference, and the deployment variables above
also resolve the key at use time.

## Example: systemd service

This unit runs the program under a dynamically allocated user, keeps the database in
`/var/lib/meal-planner`, and passes the token as a systemd credential. The credential file is
readable only by root on disk, and systemd gives the service a private copy at startup.

1. Install the binary at `/usr/local/bin/meal-planner`.
2. Store the token where only root can read it:

   ```bash
   sudo install -d -m 700 /etc/meal-planner
   sudo install -m 600 /dev/stdin /etc/meal-planner/telegram-bot-token
   ```

   Paste the token, press Enter, then press Ctrl-D. Reading from standard input keeps the token
   out of your shell history.

3. Install the unit file from [`deploy/systemd/meal-planner.service`](../deploy/systemd/meal-planner.service):

   ```bash
   sudo install -m 644 deploy/systemd/meal-planner.service /etc/systemd/system/
   ```

   The unit's `StateDirectory=` creates `/var/lib/meal-planner` and gives the service user
   ownership of it. `UMask=0077` makes the database readable only by that user.
   `LoadCredential=` copies the token into a private credentials directory, which `%d` names.

4. Start it and check the log:

   ```bash
   sudo systemctl daemon-reload
   sudo systemctl enable --now meal-planner
   journalctl -u meal-planner -f
   ```

## Example: Docker Compose

The project does not publish a container image yet, but the repository includes a
[`Dockerfile`](../Dockerfile) and a [`compose.yaml`](../compose.yaml) that build and run one. You
need Docker with the Compose plugin; you don't need Go installed.

The image holds only the static binary and runs it as an unprivileged user, UID 65532. It keeps
the database at `/data/meal-planner.db` in a volume whose directory only that user can open. The
Compose file mounts the token as a secret at `/run/secrets/telegram-bot-token`, runs the container
with a read-only filesystem and no extra privileges, and restarts it only on failure.

1. From a checkout of the repository, store the token in `secrets/telegram-bot-token`:

   ```bash
   install -d -m 700 secrets
   install -m 644 /dev/stdin secrets/telegram-bot-token
   ```

   Paste the token, press Enter, then press Ctrl-D. Git ignores the `secrets` directory. The file
   must be readable by the container's user, which is not your user, so it is mode 644. Mode 700
   on the directory keeps other users on the machine from reading it.

2. Build and start the container, then check the log:

   ```bash
   docker compose up --build -d
   docker compose logs -f
   ```

The database lives in a Docker volume named after the checkout's directory, such as
`meal-planner_meal-planner-data`. `docker compose down` keeps the volume. Don't add `-v`, because
that deletes the database.

To back up, stop the container, copy the file out, and restrict the copy:

```bash
docker compose stop
docker compose cp meal-planner:/data/meal-planner.db "meal-planner-$(date +%F).db"
chmod 600 "meal-planner-$(date +%F).db"
docker compose start
```

To restore, stop the container and copy the backup back into the volume. The image has no shell,
so this uses a short-lived BusyBox container, which also gives the file back to the program's
user and deletes any journal left by a crash, which SQLite would otherwise replay onto the
restored file. Restoring with `docker compose cp` leaves the file owned by root, and the program
then fails with `attempt to write a readonly database`.

```bash
docker compose stop
docker run --rm --volumes-from "$(docker compose ps -aq meal-planner)" -v "$PWD:/backup:ro" \
  busybox sh -c 'rm -f /data/meal-planner.db-journal &&
    install -o 65532 -g 65532 -m 600 /backup/meal-planner-2026-12-10.db /data/meal-planner.db'
docker compose start
```

Replace `meal-planner-2026-12-10.db` with the name of your backup file in the current directory.
Git ignores `.db` files, so a backup in the checkout can't be committed by accident.

### Other container setups

To run the image without Compose, or under Kubernetes, mount a volume at `/data` and the token as
a secret file, and set `TELEGRAM_BOT_TOKEN_FILE` to the file's path inside the container. Make the
file readable by UID 65532. Don't pass the token with `docker run -e`, because `docker inspect`
shows it.

A named Docker volume starts with the image's `/data` directory, which UID 65532 already owns. A
host directory bind-mounted at `/data` does not, so make it writable by that user with
`sudo chown 65532:65532` and `chmod 700`, or set `securityContext.fsGroup: 65532` on Kubernetes.
Otherwise the program exits with `apply schema: unable to open database file (14)`.
