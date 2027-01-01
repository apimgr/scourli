# CLI Reference

Scourli provides a comprehensive command-line interface for server management and a separate CLI client for searching from the terminal.

## Server CLI

The server binary includes management commands.

### Basic Commands

```bash
# Show help
scourli --help

# Show version
scourli --version

# Check server status
scourli --status
```

The shared `--color` option accepts `auto` or any truthy or falsey value, such
as `on`/`off`, `yes`/`no`, `1`/`0`, and `true`/`false`. Help and completions
show `auto|on|off`; `auto` detects terminal support. A non-empty `NO_COLOR`
forces plain output and cannot be overridden. `TERM=dumb` blocks configured
color; `--color=on` can enable ANSI color sequences there, but never terminal
control sequences or emojis. Emojis are disabled for `TERM=dumb`, and pipes
and files always receive plain output. The shared `--lang` option selects a
supported language, and `--shell` prints shell integration instructions.

`scourli --status` includes the Tor lifecycle summary and, when configured,
the I2P eepsite lifecycle. I2P reports the exact state token `disabled`,
`no_provider`, `starting`, `building`, `running` (with its provider), or
`error`; the public `.b32.i2p` address follows only when running.

The status output also reads the last successful release check from `server.db`
without contacting the release service. It reports `available` or `current`
only when that check is at most 48 hours old and was made for the running
binary; otherwise it reports `unknown`. It includes the last successful check
time when one exists and reports a failed latest scheduled check without
replacing the last successful result. A failed or stale update check does not
change service health or the `--status` exit code.

### Shell Completions

Both binaries include their completion generators. `--shell completions`
prints a script to standard output, and `--shell init` prints the command to
load that script in the current shell. Omitting the shell name detects it from
`$SHELL`.

Programmable completions are available for Bash, Zsh, Fish, PowerShell, and
PowerShell Core (`pwsh`). POSIX `sh`, `dash`, and `ksh` do not support
programmable completion; requesting a completion script for one returns a
usage error with exit code 2. Their `init` command prints a comment-only safe
no-op, so evaluating it has no effect. If either output command cannot write
to standard output, it prints one error to standard error and exits with code
74.

```bash
# Evaluate the detected shell's init command in the current shell
eval "$(scourli --shell init)"
eval "$(scourli-cli --shell init)"

# Generate a script explicitly
scourli --shell completions bash
scourli-cli --shell completions zsh
```

For persistent completion, add the corresponding init command to the shell's
startup file. Fish uses its native pipeline form:

```fish
scourli --shell init fish | source
scourli-cli --shell init fish | source
```

### Running the Server

Run these server commands on the host yourself — not by AI.

```bash
# Start server with defaults
scourli

# Start with custom port
scourli --port 64080

# Start with custom config directory
scourli --config /etc/apimgr/scourli

# Start with custom data directory
scourli --data /var/lib/apimgr/scourli

# Start in development mode
scourli --mode development

# Start as daemon
scourli --daemon
```

### Service Management

These commands control the service installed on the machine. Run them yourself
on the deployment machine; do not have an AI agent execute them.

```bash
# Install as system service
scourli --service --install

# Uninstall system service
scourli --service --uninstall

# Start service
scourli --service start

# Stop service
scourli --service stop

# Restart service
scourli --service restart

# Reload configuration
scourli --service reload

# Disable or remove service
scourli --service --disable
scourli --service --uninstall

# Show service help
scourli --service --help
```

Service help also reports whether a service is installed, its running/stopped/
disabled state, whether it is configured for autostart, and the PID when one is
available. If the host service manager cannot provide that status, the output
states that status is unavailable rather than guessing.

`--service --uninstall` prompts for confirmation, then removes the service and
deletes its configuration, data, cache, logs, backups, PID file, and
server-created system user/group. The server binary remains installed. Use
`--service --disable` to stop and disable the service while keeping its files
and data.

### Maintenance Commands

```bash
# Create backup
scourli --maintenance backup

# Include optional SSL files and data files
scourli --maintenance backup --include-ssl --include-data

# Verify the newest backup without restoring it
scourli --maintenance backup test
# Also verifies any present daily/hourly incrementals against their bases.
# Encrypted archives read SCOURLI_BACKUP_PASSWORD or prompt in the terminal.

# Verify a specific backup
scourli --maintenance backup test /path/to/backup.tar.gz.enc

# Restore from backup
scourli --maintenance restore /path/to/backup.tar.gz
# Without a filename, restores the newest full backup after typed confirmation.
# Encrypted restore reads SCOURLI_BACKUP_PASSWORD or prompts in the terminal,
# then reads SCOURLI_BACKUP_PASSWORD_NEW or prompts twice for future backups.

# Initialize first-run configuration or get privileged recovery guidance
scourli --maintenance setup

```

After a successful restore, the CLI prints the start command detected for the
installed service manager. The restore command never starts or stops the
service; on a new server, stop the service before restoring and run the printed
start command afterward. If no installed service manager is detected, the CLI
logs the detection error and reports that no start command is available; it does
not invent a command.

Setup creates the default `server.yml` only when it is missing. For an existing
configuration, root receives read-only recovery guidance; setup never resets or
rewrites existing settings, credentials, or runtime data.

# Rotate a server secret
scourli --maintenance secret rotate installation_secret
scourli --maintenance secret rotate encryption_key

# Manage API tokens
scourli --maintenance token list
scourli --maintenance token revoke <prefix>

# Export one owner's data (TOKEN_PREFIX comes from `--maintenance token list`)
scourli --maintenance data export --owner TOKEN_PREFIX [--output FILE]

# Delete one owner and all their resources
scourli --maintenance data delete --owner TOKEN_PREFIX [--yes]

# Print compliance status
scourli --maintenance compliance report

# List coordinated-disclosure reports without exposing report content
scourli --maintenance security list [--status received|triaged|confirmed|patching|disclosed|wont_fix]

# View report metadata and researcher-visible comment
scourli --maintenance security show sec_0123456789abcdef

# Export the already-encrypted report message
scourli --maintenance security export sec_0123456789abcdef [--output FILE]

# Update report triage and researcher-visible fields
scourli --maintenance security update sec_0123456789abcdef --status triaged --comment "Under review"

# Preview and validate every email template without sending
scourli --maintenance email test --dry-run

# Send a test email to the configured reply-to address
scourli --maintenance email test

# Send to a specific address
scourli --maintenance email test --to operator@example.com

# Inspect and operate the built-in scheduler
scourli --maintenance scheduler list
scourli --maintenance scheduler show backup_daily
scourli --maintenance scheduler run backup_daily
scourli --maintenance scheduler enable backup_hourly
scourli --maintenance scheduler disable backup_hourly
scourli --maintenance scheduler history backup_daily

# Manage the coordinated-disclosure PGP keypair
scourli --maintenance pgp generate
scourli --maintenance pgp rotate
scourli --maintenance pgp publish
scourli --maintenance pgp export public [path]
scourli --maintenance pgp export private <path>
scourli --maintenance pgp import <file>
scourli --maintenance pgp delete

# Show merged configuration with source layers and masked secrets
scourli --maintenance config show

# Show maintenance help
scourli --maintenance --help
```

Scheduler maintenance uses the local configuration and shared scheduler
database. `run` executes the same task code in the maintenance process with the
same task lock and persisted history; it does not start the recurring scheduler
loop. Enabled-state changes are written to the configuration file that supplies the
setting and applied
by the running server on its next configuration reload.

PGP rotation keeps the retired encrypted private key in
`{config_dir}/security/pgp.priv.old.asc.enc` for 30 days for already-issued
notifications and public-key fetches. A second PGP rotation during that period
replaces the earlier `.old` key with the key being retired and starts a new
30-day grace period. Stored reports are re-encrypted transactionally during
rotation.

Encryption-key rotation re-encrypts owner and linked API token copies,
AES-encrypted security reports and contacts, QR short-link destinations, and
DNS provider credentials. The previous key is stored wrapped in the database
for a 30-day grace period; interrupted re-encryption resumes at server startup.
Another rotation is refused while that grace period is active.

Backup creation uses `backup.encryption.password` from `secrets.yml`
without prompting. Testing or restoring an encrypted archive prompts for that
archive's password.

Owner data export and deletion require the operator token or root. Export writes
a mode `0600` JSON file in the current directory by default; use `--output -`
for JSON on stdout or name a file explicitly. Exports contain owner and token
metadata and owned resources, never token values, hashes, or audit/security
logs. Deletion removes the owner, tokens, and owned resources in one transaction
after you confirm the owner ID; `--yes` skips the prompt for automation.

With SQLite, backups include `server.db` as a consistent snapshot, including
committed WAL data. With remote libSQL/Turso, the remote database is backed up
through its provider; the archive does not contain a database snapshot. In both
modes, `app_secrets.json` contains every app-secret row, including active
rotation rows. Backups include `server.yml`, `secrets.yml` when present,
`server.d/` and `template/` when present, and branding files under
`{data_dir}/assets/` even without `--include-data`. Other data files are
omitted unless `--include-data` is supplied. The optional `{config_dir}/ssl/`
tree is omitted unless `--include-ssl` is supplied. Referenced cache TLS files
and external manually configured server certificates are included
automatically; unrelated files directly under `{config_dir}` are not archived.
The backup copy of `secrets.yml` blanks `server.operator_token` and
`backup.encryption.password`; other configured credentials remain
available for restoring service configuration. Restore preserves the target
server's operator token and does not import an archived token. If the target
has no operator token, it remains blank so startup can generate a new one.
SQLite restores replace the local database together with archived configuration
and data. A restore into a remote database leaves existing live rows intact and
applies archived secrets only when its `app_secrets` table is empty. If archived
and live installation secrets or PGP fingerprints differ, the live remote key
material remains authoritative and the restore reports the mismatch.

Backups normally use the primary `backup.dir`. If that directory is unavailable,
Scourli writes to `{data_dir}/backup/`, logs a warning, and keeps the primary
path for later recovery. When the primary returns, fallback archives are copied
back and verified before they are removed locally. Backup listings include both
locations. The first successful backup records the default primary path in
`{data_dir}/backup.state`, so later starts keep using the same location. The
primary must pass a write probe within 30 seconds; after a backup has been
written there, its `.{internal_name}-backup` marker must also exist. If a mounted
backup disk is deliberately emptied or replaced, recreate that marker file.

### Update Management

```bash
# Check for updates
scourli --update check

# Update to latest version
scourli --update yes

# Update channels (stable | beta | devel)
scourli --update branch beta
scourli --update branch devel
```

An update preserves a sibling `.previous` binary and a mode `0600`
`.update-pending.json` record until the candidate binds its listeners and
passes the 60-second startup readiness deadline. A matching one-shot attempt
marker lets the restarted service skip recovery for that start. If readiness
fails, the next eligible startup restores `.previous`; installed and failed
notifications are sent only after the corresponding readiness or rollback
result is known. Windows service and per-user service updates are supervised
for up to 90 seconds by the elevated updater or installing user.

Update checks are unprivileged. System installs require a root-started or
elevated updater. A per-user install is allowed only when the effective user
owns the regular executable and its owner-writable directory. The updater
never escalates privileges.

The stable channel accepts `MAJOR.MINOR.PATCH` releases with an optional `v` or
`V` prefix and selects the highest SemVer version. Beta releases use either
`YYYYMMDDHHMMSS-beta` or `MAJOR.MINOR.PATCH-beta`, with an optional `v` or `V`
prefix on the SemVer form. Beta candidates compare within their tag format;
different beta formats compare by GitHub publication time. The beta channel
compares the highest stable release with the newest beta release by GitHub
publication time, with stable winning an exact tie. The devel channel selects
the newest published candidate across devel, beta, and stable releases. The
scheduled `update_check` task applies `update.defer_days` to stable and beta
releases; manual checks bypass that delay, and devel ignores it.

### Tor Management

Tor is managed by the server over its loopback-only control endpoint:

```bash
scourli --maintenance tor status
scourli --maintenance tor validate
scourli --maintenance tor restart
scourli --maintenance tor regenerate
scourli --maintenance tor vanity start <prefix> [--workers <count>]
scourli --maintenance tor vanity stop
scourli --maintenance tor vanity apply
scourli --maintenance tor import-keys <path>
```

Regenerating the address, applying a vanity candidate, and importing keys ask
for an explicit `yes` confirmation; pass `--yes` for scripted operation. Key
imports take an absolute path to a Tor key directory readable by the server.
The loopback request sends the path and confirmation only; private key bytes
remain on disk.

Vanity search defaults to one fewer worker than the number of logical CPUs
(minimum one); `--workers` accepts an explicit count from 1 through the
logical CPU count. A running search can be cancelled, and candidates already
found remain available to apply.

Email testing requires configured SMTP. The recipient defaults to
`notify.email.reply_to`; `--to ADDRESS` overrides it. The
`--dry-run` option previews and validates every built-in and configured email
template without connecting to SMTP.

Security report commands require the operator token or root. `show` omits the
encrypted report body. `export` writes the stored encrypted message to a mode
`0600` file (default `TRACKING_ID.asc`); `--output -` writes it to stdout.
Updating a report can move its status forward, set a researcher-visible
comment, expected disclosure date, or severity. Disclosing a report writes its
acknowledgment row in the same database transaction.

Scheduler status and task execution use the local configuration and shared
scheduler database; no running server or operator token is required. `run`
executes the task in the maintenance process with the same database lock and
history as a server run. Enabling or disabling a skippable task updates its
`enabled` setting under `scheduler.{task}` in the configuration file that
supplies it,
and the running server applies the change on its next configuration reload.
Required tasks cannot be disabled.

## CLI Client

The CLI client (`scourli-cli`) provides a terminal-based search experience.

### Installation

Download the matching client binary from [the latest release](https://github.com/apimgr/scourli/releases/latest):

| Platform | Binary |
|----------|--------|
| Linux amd64 | `scourli-cli-linux-amd64` |
| Linux arm64 | `scourli-cli-linux-arm64` |
| macOS amd64 | `scourli-cli-darwin-amd64` |
| macOS arm64 | `scourli-cli-darwin-arm64` |
| Windows amd64 | `scourli-cli-windows-amd64.exe` |
| Windows arm64 | `scourli-cli-windows-arm64.exe` |
| FreeBSD amd64 | `scourli-cli-freebsd-amd64` |
| FreeBSD arm64 | `scourli-cli-freebsd-arm64` |

The default CLI is static and portable across Linux distributions. An optional
native GUI build is published separately for Linux, macOS, and Windows as
`scourli-cli-gui-{os}-{arch}[.exe]`; it is dynamically linked and does not
replace itself through the default CLI's update flow. Download that artifact
when you want the native GUI. BSD uses the TUI build.

On Unix-like systems, make the downloaded file executable and place it on your
`PATH`:

```bash
# Example: Linux amd64
curl -q -LSsfO https://github.com/apimgr/scourli/releases/latest/download/scourli-cli-linux-amd64
chmod +x scourli-cli-linux-amd64
sudo mv scourli-cli-linux-amd64 /usr/local/bin/scourli-cli
```

On macOS, remove the quarantine attribute after installing with
`xattr -d com.apple.quarantine /usr/local/bin/scourli-cli`.

### Configuration

The client stores settings in `~/.config/apimgr/scourli/cli.yml` with owner-only
permissions. It creates the file on first run with sane defaults, without
replacing an existing configuration. On first launch, it opens a setup wizard
when a terminal or local display is available.

```yaml
server:
  primary: https://YOUR_SERVER
  api_version: v1
  timeout: 30s
  retry: 3
  retry_delay: 1s
auth:
  token: ""
  token_file: ""
display:
  # auto, gui, or tui
  mode: auto
output:
  # table, json, or plain
  format: table
  color: auto
  pager: auto
log:
  level: warn
  file: ""
  rotate: weekly,50MB
  keep: none
cache:
  enabled: true
  ttl: 5m
  max_size: 100MB
defaults:
  page: 1
  limit: 20
update:
  auto: false
```

Set `auth.token` in `cli.yml` for protected commands. Public searches do not
require a token. The client also accepts `--server`, `--token`, `--token-file`,
`--format`, `--page`, and `--limit` flags. Token lookup uses `--token`,
`SCOURLI_TOKEN`, `TOKEN`, then `auth.token`; `--token-file` is an explicit
one-run source. A supplied `--token` is saved only after the server confirms it
with `/api/{api_version}/server/auth/check`, and it replaces a configured token only after
that token returns `401`. Timeouts, network failures, and other indeterminate
responses leave the configured token unchanged. Environment and token-file
values are never saved to `cli.yml`. When an anonymous alert creation returns
an owner token, the client saves it to `auth.token` with mode `0600` and prints
the config-file path once to stderr.

CLI logs use the server's default rotation policy: rotate at 00:00 UTC Monday
or when the file reaches 50 MB, whichever comes first. `keep: none` deletes
rotated files immediately; compression is disabled. The response cache defaults
to a five-minute TTL and a 100 MB maximum.

On first launch, the setup wizard selects the native GUI for a local display
and the TUI for a terminal session. SSH and Mosh sessions use the TUI even when
X forwarding is available. A `TERM=dumb` or narrower-than-40-column terminal
uses inline prompts instead; without an interactive terminal, configure
`server.primary` in `cli.yml` or pass `--server`. Server candidates are checked
with `GET /api/autodiscover`; a candidate is accepted only when its discovery
document identifies Scourli. Resolution checks `--server`,
`SCOURLI_SERVER_PRIMARY`, `DOMAIN` with optional `PORT`, `server.primary`, and
the embedded official site, in that order. An invalid explicit address is an
error; invalid configured or default addresses are skipped.

The wizard verifies the project identity before checking an optional token,
then saves the validated URL and token to the active `cli.yml`. When using
`--config profile.yml`, “Set as default
server” also writes those values to the default `cli.yml`; leaving “Save to
configuration” unchecked applies the values only to the current run. The GUI
also offers a per-user “Start automatically on login” option on supported
platforms.

Check for a client update with `scourli-cli --update check`. Install a verified
update from the configured server with `scourli-cli --update yes`; the client
checks the published SHA-256 before replacing and restarting its binary.
With `update.auto: true`, the client installs an available update automatically
only when it is running non-interactively. Interactive runs ask before
installing.

Update lifecycle audit events are written to `cli.log` and stderr as UTC
audit-format lines. A successful update event is recorded by the new process
after it starts; checksum failures and enforced minimum-version refusals are
recorded at the decision point. The client sends no telemetry.

### Basic Usage

```bash
# Search for something
scourli-cli "privacy tools"

# Select pagination and result count
scourli-cli --page 2 --limit 5 "privacy"

# Render JSON output
scourli-cli --format json "privacy"

# Start the automatically selected GUI or TUI
scourli-cli

# Write a private alert's raw RSS feed to standard output
scourli-cli alerts rss RSS_TOKEN

# Inspect sanitized remote source failures (requires the operator token)
scourli-cli source-details

# List all alerts (requires the operator token)
scourli-cli alerts list

# Search with API filters
scourli-cli search "privacy tools" category=news region=us time_range=week engines=google,bing
```

Use the `rss_token` returned when creating the alert; the manage token is a
different credential. The command writes the XML feed without formatting it.

`--version` prints the actual binary name and a stable build metadata block:

```text
scourli-cli 1.2.3 (abc1234)
Built: 2026-11-28T12:00:00Z
Go: <runtime Go version>
OS/Arch: linux/amd64
```

When a server is configured, the output also includes its address and version
compatibility result after the build metadata.

### GUI and TUI Modes

The optional `scourli-cli-gui` release artifact includes the native GUI on
Linux, macOS, and Windows. The default `scourli-cli` artifact is static and
opens the TUI on a local terminal; when GUI support is present, a local display
opens the GUI by default. SSH and Mosh sessions use the TUI. Set
`display.mode: gui` or `display.mode: tui` in `cli.yml` to choose a mode
explicitly. BSD builds use the TUI because the native GUI backend is not
available there.

Without a terminal or local display, running with no command returns a usage
error (exit code 2); configure `server.primary` or pass a command instead.

The GUI and TUI each provide a screen or view for every server-facing CLI leaf
command, in the same order as `scourli-cli --help`. Select a command, fill its
structured fields, and run it; the interface displays the command output or
validation error. This includes search, health, configuration, preferences,
alerts, and the other API-backed commands. The GUI uses the
operating system's light or dark theme. The TUI adapts to terminal size and
provides keyboard help with `?`; use `j`/`k` to choose a command, Enter to open
it, and Tab to move between its fields and the Run action.

Guest preferences support `scourli-cli preferences show`,
`scourli-cli preferences export`, and `scourli-cli preferences import CODE`.
Export prints the portable code and full URL.
Import reports the values accepted by the server. The server writes preference
cookies only when the request carries accepted Preferences consent, so a CLI
import without that browser consent reports `consent_required` and does not
change browser cookies.

#### Exit Codes

Errors go to standard error. The client returns the shared exit codes for the
specific failure type:

| Code | Meaning |
|------|---------|
| `0` | Success |
| `1` | General runtime error |
| `2` | Usage error, including unsupported programmable-completion shells |
| `65` | Invalid input rejected by the server (`VALIDATION_FAILED`) |
| `66` | Requested resource or input file not found |
| `69` | Server connection or required capability unavailable |
| `74` | Client file or device I/O failure |
| `77` | Authentication or permission denied |
| `78` | Invalid or missing client configuration |

### TUI Mode

The TUI launches automatically when `scourli-cli` is run interactively in a
terminal without a local graphical display and with no search query. A local
graphical display opens the GUI by default; there is no `--tui` flag.

```bash
scourli-cli
```

TUI features:

- Interactive search input
- Category, engine, safe-search, language, region, and date-range filters
- Navigate results with arrow keys
- Open results in browser
- Search history
- Bang command support

### TUI Keyboard Shortcuts

| Key | Action |
|-----|--------|
| `Enter` | Submit the search, advance/apply filter fields, or refresh the selected result view |
| `↑/↓`, `j`/`k` | Navigate results |
| `Page Up`/`Page Down`, `h`/`l` | Move through results by a page |
| `/` | Focus search input |
| `f` | Edit search filters |
| `Tab`/`Shift+Tab` | Move between filter fields |
| `Esc` or `b` | Cancel filter editing, or clear results and return to search |
| `q` | Quit |
| `?` | Show keyboard help |

### Output Formats

#### Text (Default)

```bash
scourli-cli "privacy"
```

Output:
```
1. Privacy - Wikipedia
   https://en.wikipedia.org/wiki/Privacy
   Privacy is the ability of an individual or group...

2. Privacy Policy Generator
   https://www.privacypolicygenerator.org/
   Generate a free privacy policy for your website...
```

#### JSON

```bash
scourli-cli --format json "privacy"
```

Output:
```json
{
  "query": "privacy",
  "results": [
    {
      "title": "Privacy - Wikipedia",
      "url": "https://en.wikipedia.org/wiki/Privacy",
      "description": "Privacy is the ability..."
    }
  ]
}
```

### Bang Commands

Use bang commands for quick redirects:

```bash
# Search Wikipedia
scourli-cli "!w privacy"

# Search Google directly
scourli-cli "!g privacy"

# Search DuckDuckGo
scourli-cli "!ddg privacy"
```

### Environment Variables

| Variable | Description |
|----------|-------------|
| `SCOURLI_SERVER_PRIMARY` | Default server URL when `--server` is omitted |
| `DOMAIN` | Server hostname or full URL when `SCOURLI_SERVER_PRIMARY` is unset |
| `PORT` | Port appended to a host in `DOMAIN`; ignored for full URLs |
| `SCOURLI_TOKEN` | API token; takes precedence over `TOKEN`; never saved |
| `TOKEN` | API token when `SCOURLI_TOKEN` is unset; never saved |
| `SCOURLI_SERVER_TIMEOUT` | Request timeout in seconds |
| `SCOURLI_OUTPUT_FORMAT` | Default output format (e.g. `table`, `json`) |
| `SCOURLI_OUTPUT_COLOR` | Color output mode (`auto`, `on`, `off`, or another truthy/falsey value) |
| `SCOURLI_OUTPUT_EMOJI` | Emoji output override (`true` or `false`) |
| `SCOURLI_DEBUG` | Enable debug output unless `--debug` explicitly overrides it |
| `NO_COLOR` | Disable ANSI colors and emojis when set to any non-empty value |
