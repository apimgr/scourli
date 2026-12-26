# Scourli

A privacy-respecting metasearch engine that aggregates results from multiple search engines while protecting your privacy.

## Features

- **Privacy-First**: No third-party analytics by default, consent-aware preferences, no remote user profiling
- **Multiple Engines**: Aggregates results from DuckDuckGo, Google, Bing, Brave, and more
- **Self-Managed**: Run your own search engine instance
- **Themes**: Dark, light, and automatic themes with configurable typography and result density
- **Mobile-Friendly**: Responsive design works on all devices
- **API Access**: Full REST API and GraphQL support
- **Bang Commands**: Quick shortcuts to search other sites (e.g., `!g` for Google, `!w` for Wikipedia)
- **Search Syntax**: Boolean operators, exact phrases, and full-page direct answers
- **Image Proxy**: Proxies images to protect your privacy
- **Tor Support**: Built-in Tor hidden service support
- **CLI Companion**: `scourli-cli` provides the required operator and search client

## Quick Start

Run these deployment commands on the host yourself — not by AI.

=== "Docker"

    ```bash
    # Run from a deployment directory outside the source checkout
    mkdir -p "$HOME/scourli-deployment" && cd "$HOME/scourli-deployment"
    docker run -d \
      --name scourli \
      -p 172.17.0.1:64580:80 \
      -v scourli_config:/config \
      -v scourli_data:/data \
      ghcr.io/apimgr/scourli:latest
    ```

=== "Binary"

    ```bash
    # Download the latest release
    curl -q -LSsfO https://github.com/apimgr/scourli/releases/latest/download/scourli-linux-amd64
    chmod +x scourli-linux-amd64
    ./scourli-linux-amd64
    ```

For Docker, open [http://172.17.0.1:64580](http://172.17.0.1:64580). The binary prints its selected URL when it starts.

## Documentation

- [Installation](installation.md) - Detailed installation instructions
- [API](api.md) - REST and GraphQL API documentation
- [CLI](cli.md) - Command-line interface reference
- [Configuration](configuration.md) - Server and client settings
- [Security](security.md) - Security model and operator guidance
- [Integrations](integrations.md) - Discovery protocols and integrations
- [Search](search.md) - Search operators and direct-answer syntax
- [Development](development.md) - Build, test, and contribution guide
- [Translation guide](translating.md) - How to contribute or review a language

## Links

- [Repository](https://github.com/apimgr/scourli)
- [Official site](https://scour.li)
- Swagger UI: `/server/docs/swagger`
- GraphiQL: `/server/docs/graphql`

## Supported Platforms

Releases are available for Linux, macOS, Windows, and FreeBSD on AMD64 and
ARM64. Docker images are available for supported container platforms. See
[Installation](installation.md) for release assets and setup steps.

## License

Scourli source code is licensed under MIT. Built binaries and images are licensed under GPL-3.0-or-later. See the [license terms](https://github.com/apimgr/scourli/blob/main/LICENSE.md).
