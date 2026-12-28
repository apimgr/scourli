# Client GUI and TUI

The client command inventory is the same in the GUI and TUI. Each listed
server-facing CLI leaf has a corresponding screen and view, and actions are
executed through the existing CLI command implementation so authentication,
validation, output formatting, and server behavior remain consistent.

The inventory follows the root help order:

| CLI leaf | GUI screen | TUI view |
| --- | --- | --- |
| `alerts create` | Create alert | Create alert |
| `alerts get` | Read alert | Read alert |
| `alerts update` | Update alert | Update alert |
| `alerts delete` | Delete alert | Delete alert |
| `alerts rss` | Alert RSS feed | Alert RSS feed |
| `answer` | Direct answer | Direct answer |
| `autocomplete` | Autocomplete | Autocomplete |
| `bangs` | Bangs | Bangs |
| `categories` | Categories | Categories |
| `engines` | Engines | Engines |
| `health` | Health | Health |
| `info` | Server information | Server information |
| `instant` | Instant answer | Instant answer |
| `metrics` | Metrics | Metrics |
| `preferences` | Preferences | Preferences |
| `related` | Related searches | Related searches |
| `search` | Search | Search |
| `status` | Status | Status |
| `widget` | Widget data | Widget data |
| `widgets` | Widgets | Widgets |

In a GUI or TUI command view, enter the same positional arguments and
`key=value` fields accepted by the matching `scourli-cli` command. Arguments
are passed as separate process arguments; shell expansion is not performed.
The interface shows command output and API error messages in the selected
view. Machine-only endpoints and server maintenance actions are intentionally
not part of the client inventory.

The `preferences` command displays the current guest cookie state. Changing
preferences requires the browser's per-device consent and is available on the
web preferences page.

## First-run setup

The setup wizard offers the same server URL, optional token, save-to-config,
default-server, and connection-test choices in the GUI and TUI. It verifies
`GET /api/autodiscover` identifies this project before sending the optional
token. The GUI also
offers a per-user autostart entry on Linux, macOS, and Windows. SSH and Mosh
sessions select the TUI; a `TERM=dumb` or narrow terminal uses the matching
inline prompts. A non-interactive run with no candidate that passes discovery
reports a configuration error rather than attempting to prompt.
