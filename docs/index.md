# Search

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
- **CLI Companion**: `search-cli` provides the required operator and search client

## Quick Start

Run these deployment commands on the host yourself — not by AI.

=== "Docker"

    ```bash
    # Run from a deployment directory outside the source checkout
    mkdir -p "$HOME/search-deployment" && cd "$HOME/search-deployment"
    docker run -d \
      --name search \
      -p 172.17.0.1:64580:80 \
      -v search_config:/config \
      -v search_data:/data \
      ghcr.io/apimgr/search:latest
    ```

=== "Binary"

    ```bash
    # Download the latest release
    curl -q -LSsfO https://github.com/apimgr/search/releases/latest/download/search-linux-amd64
    chmod +x search-linux-amd64
    ./search-linux-amd64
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

- [Repository](https://github.com/apimgr/search)
- [Official site](https://scour.li)
- Swagger UI: `/server/docs/swagger`
- GraphiQL: `/server/docs/graphql`

## Supported Platforms

Releases are available for Linux, macOS, Windows, and FreeBSD on AMD64 and
ARM64. Docker images are available for supported container platforms. See
[Installation](installation.md) for release assets and setup steps.

## License

Search is released under the [MIT License](https://github.com/apimgr/search/blob/main/LICENSE.md).
