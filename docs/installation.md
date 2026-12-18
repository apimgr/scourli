# Installation

Search can be installed in several ways depending on your environment and preferences.

Run these deployment commands on the host yourself — not by AI. Commands that
install binaries, change system services, or manage Docker belong on the
deployment machine.

## Docker (Recommended)

The easiest way to run Search is using Docker:

```bash
# Run from a deployment directory outside the source checkout
mkdir -p "$HOME/search-deployment" && cd "$HOME/search-deployment"
docker run -d \
  --name search \
  -p 172.17.0.1:64580:80 \
  -v search_data:/data \
  -v search_config:/config \
  ghcr.io/apimgr/search:latest
```

### Docker Compose

Use the repository's production Compose file from a deployment directory outside
the source checkout. Its relative `volumes/` mounts then keep runtime data out of
the project tree.

```bash
git clone https://github.com/apimgr/search.git search-source
DEPLOY_DIR="$HOME/search-deployment"
mkdir -p "$DEPLOY_DIR"
cp search-source/docker/docker-compose.yml "$DEPLOY_DIR/docker-compose.yml"
cd "$DEPLOY_DIR"
docker compose up -d
```

## Binary Installation

### Download

Download the latest release for your platform from the [releases page](https://github.com/apimgr/search/releases).

=== "Linux (AMD64)"

    ```bash
    curl -q -LSsfO https://github.com/apimgr/search/releases/latest/download/search-linux-amd64
    chmod +x search-linux-amd64
    sudo mv search-linux-amd64 /usr/local/bin/search
    ```

=== "Linux (ARM64)"

    ```bash
    curl -q -LSsfO https://github.com/apimgr/search/releases/latest/download/search-linux-arm64
    chmod +x search-linux-arm64
    sudo mv search-linux-arm64 /usr/local/bin/search
    ```

=== "macOS (AMD64)"

    ```bash
    curl -q -LSsfO https://github.com/apimgr/search/releases/latest/download/search-darwin-amd64
    chmod +x search-darwin-amd64
    xattr -d com.apple.quarantine search-darwin-amd64 2>/dev/null || true
    sudo mv search-darwin-amd64 /usr/local/bin/search
    ```

=== "macOS (ARM64)"

    ```bash
    curl -q -LSsfO https://github.com/apimgr/search/releases/latest/download/search-darwin-arm64
    chmod +x search-darwin-arm64
    xattr -d com.apple.quarantine search-darwin-arm64 2>/dev/null || true
    sudo mv search-darwin-arm64 /usr/local/bin/search
    ```

=== "Windows (AMD64)"

    ```powershell
    Invoke-WebRequest -Uri https://github.com/apimgr/search/releases/latest/download/search-windows-amd64.exe -OutFile search.exe
    .\search.exe
    ```

=== "Windows (ARM64)"

    ```powershell
    Invoke-WebRequest -Uri https://github.com/apimgr/search/releases/latest/download/search-windows-arm64.exe -OutFile search.exe
    .\search.exe
    ```

=== "FreeBSD (AMD64)"

    ```sh
    fetch https://github.com/apimgr/search/releases/latest/download/search-freebsd-amd64
    chmod +x search-freebsd-amd64
    sudo install -m 0755 search-freebsd-amd64 /usr/local/bin/search
    ```

=== "FreeBSD (ARM64)"

    ```sh
    fetch https://github.com/apimgr/search/releases/latest/download/search-freebsd-arm64
    chmod +x search-freebsd-arm64
    sudo install -m 0755 search-freebsd-arm64 /usr/local/bin/search
    ```

The same eight operating system and architecture combinations are published
for `search-cli`. Use the [GitHub releases page](https://github.com/apimgr/search/releases)
to select the matching `search-cli-{os}-{arch}` asset; Windows assets end in
`.exe`.

### Running as a Service

#### Systemd (Linux)

Install and start the managed systemd service:

```bash
sudo search --service --install
```

The server also installs native services on Linux hosts running OpenRC, runit,
s6, or SysVinit, and on macOS (launchd), FreeBSD (rc.d), and Windows (Service
Control Manager). `search --service --install` detects the host manager and
installs, enables, and starts the service. When system privileges are
unavailable, Linux uses a systemd user service and macOS uses a LaunchAgent;
platforms without a user service manager report that limitation.

On Windows, an explicit system-service install can request UAC elevation from
an interactive desktop. In an interactive console without a desktop, Search
offers the Windows `runas` fallback only after you choose the elevated install
and enter the target account name; Windows handles password entry. Background
and other non-interactive runs never request elevation.

## First Run

For the Docker command above, access the web interface at `http://172.17.0.1:64580`. A binary installation prints its selected URL when it starts.

On first run, Search auto-generates `server.yml` with defaults and stores the random operator token in the private `secrets.yml` file. The final startup banner shows the resolved server URLs, effective user and group, known public listener addresses, startup time, and any active Tor/I2P addresses. If this start generated the operator token, the banner includes it once; configured outbound SMTP settings are not shown as a listener. No setup wizard or admin account is required for server startup.

## Installable Browser App

Search can be installed from a supported browser's install or add-to-home-screen
control in the page body's Install section. On iOS, that section opens the
platform-specific add-to-home-screen instructions. Service workers require
HTTPS, except on browser-recognized local development origins. The worker caches static assets and eligible public pages;
it does not promise that every search or private page works offline. After a
page loads, it stores the current language's offline title and message so a
later network failure can show a translated fallback. The worker synthesizes
that fallback; Search does not publish a static `/offline.html` page. Eligible
public information pages are cached separately for the current theme, language,
and consent choice, so offline pages keep the same shared layout and privacy
banner state as the corresponding online view. The worker caps its cache at
50 MiB, expires static assets after seven days, checks available browser storage
before large writes, and never caches API responses. Notes stay in browser-local
IndexedDB for offline access and are removed when site data is reset.

## Upgrading

### Docker

```bash
mkdir -p "$HOME/search-deployment" && cd "$HOME/search-deployment"
docker pull ghcr.io/apimgr/search:latest
docker stop search
docker rm search
docker run -d \
  --name search \
  -p 172.17.0.1:64580:80 \
  -v search_data:/data \
  -v search_config:/config \
  ghcr.io/apimgr/search:latest
```

### Binary

```bash
search --update yes
```

Or manually:

```bash
# Stop the service through the detected host manager
sudo search --service stop

# Download new version
curl -q -LSsfO https://github.com/apimgr/search/releases/latest/download/search-linux-amd64
chmod +x search-linux-amd64
sudo mv search-linux-amd64 /usr/local/bin/search

# Start the service through the detected host manager
sudo search --service start
```
