# Translation Guide

Thank you for helping translate Scourli. The English locale at
`src/common/i18n/locales/en.json` is the source of truth for message keys and
meaning. Translators edit their locale file, never `en.json`.

## Current languages

Scourli ships 15 embedded locale files. The registry and default-enabled locale
set contain the same languages.

| Code | Language | Native name | Direction |
|------|----------|-------------|-----------|
| `ar` | Arabic | العربية | RTL |
| `de` | German | Deutsch | LTR |
| `en` | English | English | LTR |
| `es` | Spanish | Español | LTR |
| `fa` | Persian | فارسی | RTL |
| `fr` | French | Français | LTR |
| `he` | Hebrew | עברית | RTL |
| `it` | Italian | Italiano | LTR |
| `ja` | Japanese | 日本語 | LTR |
| `nl` | Dutch | Nederlands | LTR |
| `pl` | Polish | Polski | LTR |
| `pt` | Portuguese | Português | LTR |
| `ru` | Russian | Русский | LTR |
| `ur` | Urdu | اردو | RTL |
| `zh` | Chinese | 中文 | LTR |

Locale credits belong in each file's `meta.translators` field when contributors
provide a preferred name or handle. The project does not claim individual
translation credits without contributor consent.

## Contribute or update a translation

Anyone may contribute. Open a pull request with one locale file, or send that
file to the maintainer. Updating an existing language follows the same process:
edit only `src/common/i18n/locales/{lang}.json`. Adding a new language also
requires its registry and `i18n.available_languages` entries;
see [Configuration](configuration.md) and [Development](development.md).

Locale files use UTF-8 JSON with the same structure and key order as `en.json`,
two-space indentation, no trailing commas, and no comments. Keep every message
key and its nesting unchanged; translate values only. A plural message under
`plurals` counts as one message key, while each locale includes exactly the
CLDR categories registered for its language. Every locale must have the same
message-key set as English and must not contain empty values.

The `graphql.descriptions` and `swagger.text` sections localize schema and
OpenAPI descriptions. Their key suffixes are generated from the English
source text; keep the keys unchanged and translate the corresponding values.
The `email.templates` section contains the default email subject and body for
each event. Preserve all `{variable}` placeholders exactly. The `client.cli`
section contains client help text and table headers; `client_cli.shell.*`
contains client shell integration help and generated-completion descriptions;
`server_cli.*` contains server CLI output and completion descriptions. The
`component_gallery.*` section labels the debug component gallery. Command
names, flags, protocol values, and other literal syntax remain unchanged. The
`offline` section supplies the service worker's translated offline title,
heading, and message; each page stores these strings with its resolved
language and text direction for use when a later navigation cannot reach the
server.

## Translation rules

- Preserve every interpolation placeholder exactly, including its name and
  braces (`{count}`, `{total}`, `{datetime}`, and all others). Its position in
  the sentence may change. Placeholders must match the English source.
- Include every CLDR plural category required by the language: `zero`, `one`,
  `two`, `few`, `many`, and `other`, as applicable. Check the language's CLDR
  cardinal rules; missing categories fail validation.
- Translate the duration units in `plurals.duration` and size units in
  `plurals.size` as unit names for each required CLDR category. The shared
  formatter supplies the locale-formatted number; do not add abbreviations or
  duplicate the number in a unit translation.
- Write whole phrases and sentences. Do not translate fragments on the
  assumption that the UI will join them together. Report unclear or incomplete
  English source strings as project issues.
- Keep a consistent formal register and a short, neutral tone. Avoid slang,
  humor, and idioms that do not translate clearly.
- Leave product and brand names, protocol and technology names, code, file
  names, configuration keys, URLs, and literal user-entered values unchanged.
- Follow local typography, including spacing before punctuation and quotation
  marks. Locale-aware numbers and dates come from the application formatter.
- AI translation is expected and encouraged. The AI writes natural, idiomatic
  translations for languages it can translate reliably; those languages do
  not wait for a native speaker before shipping. If the AI cannot produce a
  reliable translation for a language, wait for a human translation instead
  of shipping guesses. Human translators may refine or correct translations
  at any time, and their corrections take precedence in later updates.

### Glossary

| English term | Translation guidance |
|--------------|----------------------|
| Scourli | Product name; keep unchanged |
| API | Keep unchanged |
| Tor, `.onion`, I2P | Keep protocol names and `.onion` unchanged |
| JSON | Keep unchanged |
| token | Translate consistently as a credential; bearer tokens authenticate requests, while alert manage and RSS tokens grant scoped access through their URLs. Do not confuse tokens with search results |
| paste | Translate as a text item submitted to a paste service; report source copy that refers to pastes if it does not fit Scourli's context |
| rotate | Replace a credential with a new one while preserving its identity |
| revoke | Disable a credential so it can no longer be used |
| linked token | A separately revocable token associated with an owner |
| RSS token | A private alert-feed credential; distinguish it from the alert's manage token |

## Review checklist

Before merging, a maintainer checks tests, placeholders, plural categories,
glossary use, and layout. Native-speaker review is welcome but is not a merge
requirement. Review the page in the target language at 320, 768, and 1280 CSS
pixels. Check right-to-left languages in their mirrored direction. Long
translations must not clip, overflow, or break controls. Scripts that the
system font stack may not cover need an appropriate `--font-family` entry and
a check that long unspaced text wraps.

Run the project test suite in Docker to verify locale keys, placeholders,
plural categories, and embedded locale files. Record reviewer sign-off in the
pull request, and update the README language list and this page's language
count when adding a locale.
