# Branding Assets

Scourli's favicon and install artwork use a faceted C inside a search lens. The
palette follows CasjaysDev Brand Identity & Artwork Generation Standard v3.0:
navy `#03091C`, cyan `#00D9F5`, blue `#1264FF`, and ice white `#F2FCFF`.
The icon masters are self-contained SVG. PNG variants were rendered from those
masters with `rsvg-convert` 2.50.7; splash screens include the app name `Scourli`.

## Asset inventory

All assets below are original content owned by the project owner. They are
publicly available, with no license or copyright claimed. They passed local
file, render, and display-size checks on 2026-11-29. They have not been
separately approved as canonical CasjaysDev emblem artwork.

| File | Format and dimensions | Bytes | Alpha | QA display |
| --- | --- | ---: | --- | --- |
| `src/server/static/images/favicon.svg` | SVG, 512×512 viewBox | 2,347 | Rounded-corner transparency | 16, 32, 48, 512 px |
| `src/server/static/images/favicon.ico` | ICO, 16×16, 32×32, 48×48 | 5,215 | Rounded-corner transparency | 16, 32, 48 px |
| `src/server/static/images/favicon-16.png` | PNG, 16×16 | 549 | Rounded-corner alpha | 16 px |
| `src/server/static/images/favicon-32.png` | PNG, 32×32 | 1,272 | Rounded-corner alpha | 32 px |
| `src/server/static/images/favicon-48.png` | PNG, 48×48 | 2,086 | Rounded-corner alpha | 48 px |
| `src/server/static/images/logo.svg` | SVG, 512×512 viewBox | 2,347 | Rounded-corner transparency | 16, 32, 96, 192 px |
| `src/server/static/icons/icon-192.svg` | SVG, 512×512 viewBox; 192×192 output | 2,347 | Rounded-corner transparency | 192 px |
| `src/server/static/icons/icon-512.svg` | SVG, 512×512 | 2,347 | Rounded-corner transparency | 512 px |
| `src/server/static/icons/icon-16.png` | PNG, 16×16 | 549 | Rounded-corner alpha | 16 px |
| `src/server/static/icons/icon-32.png` | PNG, 32×32 | 1,272 | Rounded-corner alpha | 32 px |
| `src/server/static/icons/icon-72.png` | PNG, 72×72 | 3,402 | Rounded-corner alpha | 72 px |
| `src/server/static/icons/icon-96.png` | PNG, 96×96 | 4,704 | Rounded-corner alpha | 96 px |
| `src/server/static/icons/icon-128.png` | PNG, 128×128 | 6,476 | Rounded-corner alpha | 128 px |
| `src/server/static/icons/icon-144.png` | PNG, 144×144 | 7,341 | Rounded-corner alpha | 144 px |
| `src/server/static/icons/icon-152.png` | PNG, 152×152 | 7,877 | Rounded-corner alpha | 152 px |
| `src/server/static/icons/icon-180.png` | PNG, 180×180 | 9,408 | Rounded-corner alpha | 180 px |
| `src/server/static/icons/icon-192.png` | PNG, 192×192 | 9,960 | Rounded-corner alpha | 192 px |
| `src/server/static/icons/icon-384.png` | PNG, 384×384 | 22,481 | Rounded-corner alpha | 384 px |
| `src/server/static/icons/icon-512.png` | PNG, 512×512 | 30,064 | Rounded-corner alpha | 512 px |
| `src/server/static/icons/icon-maskable.svg` | SVG, 512×512 | 2,364 | Opaque background | 192, 512 px |
| `src/server/static/icons/icon-maskable-192.png` | PNG, 192×192 | 8,464 | Opaque RGB | 192 px |
| `src/server/static/icons/icon-maskable-512.png` | PNG, 512×512 | 25,191 | Opaque RGB | 512 px |
| `src/server/static/icons/shortcut-preferences.svg` | SVG, 512×512 | 558 | Opaque background | 96 px |
| `src/server/static/icons/shortcut-preferences.png` | PNG, 96×96 | 3,429 | Opaque RGB | 96 px |
| `src/server/static/splash/iphone-1179x2556.svg` | SVG, 1179×2556 | 3,091 | Opaque background | 1179×2556 px |
| `src/server/static/splash/iphone-1179x2556.png` | PNG, 1179×2556 | 196,706 | Opaque RGB | 1179×2556 px |
| `src/server/static/splash/iphone-1284x2778.svg` | SVG, 1284×2778 | 3,091 | Opaque background | 1284×2778 px |
| `src/server/static/splash/iphone-1284x2778.png` | PNG, 1284×2778 | 215,939 | Opaque RGB | 1284×2778 px |

The favicon and maskable artwork intentionally have no lettering. The app name
is set in the splash screens. App icon paths and sizes are listed in
`src/server/static/manifest.json`; `src/server/static/sw.js` precaches the
logo, favicon, and install artwork. The embedded multi-resolution ICO is served at
`/favicon.ico`; a configured custom favicon is served through the branding
asset pipeline. Re-render PNG exports from the adjacent SVG master when
changing the mark.
