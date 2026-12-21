# Installation

Scourli can be installed in several ways depending on your environment and preferences.

Run these deployment commands on the host yourself — not by AI. Commands that
install binaries, change system services, or manage Docker belong on the
deployment machine.

## Docker (Recommended)

The easiest way to run Scourli is using Docker:

```bash
# Run from a deployment directory outside the source checkout
mkdir -p "$HOME/scourli-deployment" && cd "$HOME/scourli-deployment"
docker run -d \
  --name scourli \
  -p 172.17.0.1:64580:80 \
  -v scourli_data:/data \
  -v scourli_config:/config \
  ghcr.io/apimgr/scourli:latest
```

### Docker Compose

Use the repository's production Compose file from a deployment directory outside
the source checkout. Its relative `volumes/` mounts then keep runtime data out of
the project tree.

```bash
git clone https://github.com/apimgr/scourli.git scourli-source
DEPLOY_DIR="$HOME/scourli-deployment"
mkdir -p "$DEPLOY_DIR"
cp scourli-source/docker/docker-compose.yml "$DEPLOY_DIR/docker-compose.yml"
cd "$DEPLOY_DIR"
docker compose up -d
```

## Binary Installation

### Download

Download the latest release for your platform from the [releases page](https://github.com/apimgr/scourli/releases).

=== "Linux (AMD64)"

    ```bash
    curl -q -LSsfO https://github.com/apimgr/scourli/releases/latest/download/scourli-linux-amd64
    chmod +x scourli-linux-amd64
    sudo mv scourli-linux-amd64 /usr/local/bin/scourli
    ```

=== "Linux (ARM64)"

    ```bash
    curl -q -LSsfO https://github.com/apimgr/scourli/releases/latest/download/scourli-linux-arm64
    chmod +x scourli-linux-arm64
    sudo mv scourli-linux-arm64 /usr/local/bin/scourli
    ```

=== "macOS (AMD64)"

    ```bash
    curl -q -LSsfO https://github.com/apimgr/scourli/releases/latest/download/scourli-darwin-amd64
    chmod +x scourli-darwin-amd64
    xattr -d com.apple.quarantine scourli-darwin-amd64 2>/dev/null || true
    sudo mv scourli-darwin-amd64 /usr/local/bin/scourli
    ```

=== "macOS (ARM64)"

    ```bash
    curl -q -LSsfO https://github.com/apimgr/scourli/releases/latest/download/scourli-darwin-arm64
    chmod +x scourli-darwin-arm64
    xattr -d com.apple.quarantine scourli-darwin-arm64 2>/dev/null || true
    sudo mv scourli-darwin-arm64 /usr/local/bin/scourli
    ```

=== "Windows (AMD64)"

    ```powershell
    Invoke-WebRequest -Uri https://github.com/apimgr/scourli/releases/latest/download/scourli-windows-amd64.exe -OutFile scourli.exe
    .\scourli.exe
    ```

=== "Windows (ARM64)"

    ```powershell
    Invoke-WebRequest -Uri https://github.com/apimgr/scourli/releases/latest/download/scourli-windows-arm64.exe -OutFile scourli.exe
    .\scourli.exe
    ```

=== "FreeBSD (AMD64)"

    ```sh
    fetch https://github.com/apimgr/scourli/releases/latest/download/scourli-freebsd-amd64
    chmod +x scourli-freebsd-amd64
    sudo install -m 0755 scourli-freebsd-amd64 /usr/local/bin/scourli
    ```

=== "FreeBSD (ARM64)"

    ```sh
    fetch https://github.com/apimgr/scourli/releases/latest/download/scourli-freebsd-arm64
    chmod +x scourli-freebsd-arm64
    sudo install -m 0755 scourli-freebsd-arm64 /usr/local/bin/scourli
    ```

The same eight operating system and architecture combinations are published
for `scourli-cli`. Use the [GitHub releases page](https://github.com/apimgr/scourli/releases)
to select the matching `scourli-cli-{os}-{arch}` asset; Windows assets end in
`.exe`.

### Running as a Service

#### Systemd (Linux)

Install and start the managed systemd service:

```bash
sudo scourli --service --install
```

The server also installs native services on Linux hosts running OpenRC, runit,
s6, or SysVinit, and on macOS (launchd), FreeBSD (rc.d), and Windows (Service
Control Manager). `scourli --service --install` detects the host manager and
installs, enables, and starts the service. When system privileges are
unavailable, Linux uses a systemd user service and macOS uses a LaunchAgent;
platforms without a user service manager report that limitation.

On Windows, an explicit system-service install can request UAC elevation from
an interactive desktop. In an interactive console without a desktop, Scourli
offers the Windows `runas` fallback only after you choose the elevated install
and enter the target account name; Windows handles password entry. Background
and other non-interactive runs never request elevation.

## First Run

For the Docker command above, access the web interface at `http://172.17.0.1:64580`. A binary installation prints its selected URL when it starts.

On first run, Scourli auto-generates `server.yml` with defaults and stores the random operator token in the private `secrets.yml` file. The final startup banner shows the resolved server URLs, effective user and group, known public listener addresses, startup time, and any active Tor/I2P addresses. If this start generated the operator token, the banner includes it once; configured outbound SMTP settings are not shown as a listener. No setup wizard or admin account is required for server startup.

## Installable Browser App

Scourli can be installed from a supported browser's install or add-to-home-screen
control in the page body's Install section. On iOS, that section opens the
platform-specific add-to-home-screen instructions. Service workers require
HTTPS, except on browser-recognized local development origins. The worker caches static assets and eligible public pages;
it does not promise that every search or private page works offline. After a
page loads, it stores the current language's offline title and message so a
later network failure can show a translated fallback. The worker synthesizes
that fallback; Scourli does not publish a static `/offline.html` page. Eligible
public information pages are cached separately for the current theme, language,
and consent choice, so offline pages keep the same shared layout and privacy
banner state as the corresponding online view. The worker caps its cache at
50 MiB, expires static assets after seven days, checks available browser storage
before large writes, and never caches API responses. Notes stay in browser-local
IndexedDB for offline access and are removed when site data is reset.

## Upgrading

### Docker

```bash
mkdir -p "$HOME/scourli-deployment" && cd "$HOME/scourli-deployment"
docker pull ghcr.io/apimgr/scourli:latest
docker stop scourli
docker rm scourli
docker run -d \
  --name scourli \
  -p 172.17.0.1:64580:80 \
  -v scourli_data:/data \
  -v scourli_config:/config \
  ghcr.io/apimgr/scourli:latest
```

### Binary

```bash
scourli --update yes
```

Or manually:

```bash
# Stop the service through the detected host manager
sudo scourli --service stop

# Download new version
curl -q -LSsfO https://github.com/apimgr/scourli/releases/latest/download/scourli-linux-amd64
chmod +x scourli-linux-amd64
sudo mv scourli-linux-amd64 /usr/local/bin/scourli

# Start the service through the detected host manager
sudo scourli --service start
```
