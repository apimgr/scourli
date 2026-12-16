# Frontend Rules (PART 16)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Use client-side rendering frameworks, client-side routing, or JavaScript for behavior available in HTML/CSS.
- Require JavaScript for core search, navigation, forms, or server-rendered pages.
- Put business decisions, consent state, theme persistence, language choice, server-known state, translations, or generated markup in JavaScript.
- Use `innerHTML`, `insertAdjacentHTML`, `document.write`, `eval`, or `new Function` in `app.js`.
- Add inline scripts/styles/handlers, unbounded SVGs, hardcoded design values, or desktop-first layouts.
- Raise JavaScript budgets to accommodate excess behavior.

## CRITICAL - ALWAYS DO
- Render pages and make decisions on the server with Go templates; keep core flows usable with JavaScript disabled.
- Use only the closed `app.js` behavior list in AI.md. Add a project-specific behavior only when IDEA.md declares the user action and why HTML/CSS cannot do it.
- Keep every project JavaScript feature optional to core use; browser-local state is allowed only when IDEA.md defines it as browser-only and unavailable without JavaScript.
- Keep shared JavaScript behavior at or below 600 lines and all nonblank, noncomment `app.js` lines at or below 1,500.
- Prefer widely available native HTML/CSS such as forms, `<details>`, `<dialog>`, `popover`, and CSS state selectors; newly available features need a working fallback.
- Keep state-changing forms functional without JavaScript. The server deduplicates identical in-flight submissions without a hidden submit ID; submit buttons show a busy state without being disabled or losing their submitted value.
- Use server-rendered form POSTs for theme and consent state. JavaScript may enhance the same POST but never owns the state.
- Use Go templates, shared components, mobile-first responsive layouts, dark/light/auto themes, accessible names, and WCAG 2.1 AA markup.
- Keep the mobile footer's overlay-address rows on one line with the address wrapping internally; validate branding image size and SVG content, serve SVG only through `<img>`, and keep branding assets under `{data_dir}/assets/`.
- Use the shared `path` helper for same-origin links, actions, and assets; apply the required `word-break` rules to long strings.
- Keep the service worker in `static/js/sw.js`; keep all other project JavaScript in `static/js/app.js` and load only documented vendor tools on their required pages.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| Does a page require JavaScript? | No; server-rendered core behavior works without it. | PART 16 |
| When may a project add JavaScript? | Only for an IDEA.md-declared action that HTML/CSS cannot provide. | PART 16, JavaScript budget and the closed list |
| Where does theme state live? | Server-rendered form/cookie flow; JS may enhance the same POST. | PART 16, Theme Toggle |
| Where does consent state live? | The server and its cookie; JS may enhance the same POST. | PART 16, Cookie Consent |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| Server-rendered page | Go template response containing the page's content and controls |
| Progressive enhancement | Optional browser behavior layered over a complete no-JS core path |
| Project JavaScript feature | A feature declared in IDEA.md with its user action and HTML/CSS limitation |

## QUICK REFERENCE
- Check AI.md PART 16 and its cross-references before frontend changes.
- Reuse shared components, classes, tokens, and responsive breakpoints.
- Test no-JS behavior and run the AI.md frontend lint/tests; `make test` includes the CSS, template, translation, and JavaScript budget checks.
- Keep this file a concise index; AI.md is authoritative.

---
For complete details, see AI.md PART 16.
