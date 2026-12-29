package graphql

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/apimgr/scourli/src/common/theme"
)

func getGraphiQLThemeCSS(mode string) string {
	switch mode {
	case "light":
		return graphiqlLightTheme
	case "auto":
		return graphiqlDarkTheme +
			"\n@media (prefers-color-scheme: light) {\n" +
			theme.CSSPaletteVariables(":root", theme.ThemePaletteLight) + "}\n"
	default:
		return graphiqlDarkTheme
	}
}

// ThemeCSS returns the self-hosted GraphiQL theme for the visitor's selected mode.
func ThemeCSS(mode string) string { return getGraphiQLThemeCSS(mode) }

// ThemeCSSVersion returns a stable URL stamp for the generated theme stylesheet.
func ThemeCSSVersion(mode string) string {
	digest := sha256.Sum256([]byte(ThemeCSS(mode)))
	return hex.EncodeToString(digest[:])
}

var (
	graphiqlDarkTheme  = theme.CSSPaletteVariables(":root", theme.ThemePaletteDark) + graphiqlThemeCSS
	graphiqlLightTheme = theme.CSSPaletteVariables(":root", theme.ThemePaletteLight) + graphiqlThemeCSS
)

const graphiqlThemeCSS = `
#graphiql { block-size: auto; direction: ltr; inline-size: 100%; max-inline-size: 100%; min-block-size: 100dvh; min-inline-size: 0; overflow-inline: clip; }
.graphiql-container { background: var(--palette-background); color: var(--palette-foreground); direction: ltr; block-size: auto; min-block-size: 100%; }
.graphiql-container .graphiql-editor-tool[aria-hidden="true"] { display: none; }
.graphiql-container, .graphiql-container .graphiql-session,
.graphiql-container .graphiql-editor, .graphiql-container .graphiql-response,
.graphiql-container .monaco-editor, .graphiql-container .monaco-editor .overflow-guard {
  box-sizing: border-box; inline-size: 100%; max-inline-size: 100%; min-inline-size: 0;
}
#graphiql .monaco-editor.code-block { display: block; overflow-x: auto; }
.graphiql-container .graphiql-session-row { flex-direction: column; min-inline-size: 0; }
.graphiql-container .graphiql-editor-column, .graphiql-container .graphiql-response-column {
  flex: 0 0 auto; inline-size: 100%; max-inline-size: 100%; min-inline-size: 0;
}
.graphiql-container .graphiql-editor-column { min-block-size: 18rem; }
.graphiql-container .graphiql-response-column { min-block-size: 18rem; }
.graphiql-container .graphiql-session-header { block-size: auto; flex-wrap: wrap; min-block-size: 44px; min-inline-size: 0; }
.graphiql-container .graphiql-tabs { max-inline-size: 100%; overflow-x: auto; }
.graphiql-container .graphiql-top-bar { block-size: auto; flex-wrap: wrap; min-block-size: 44px; min-inline-size: 0; }
.graphiql-container .graphiql-top-bar-endpoint-url { min-inline-size: 0; overflow-wrap: anywhere; }
.graphiql-container .graphiql-execute-button,
.graphiql-container .graphiql-execute-button-segment,
.graphiql-container .graphiql-activity-rail-item,
.graphiql-container .graphiql-activity-rail-settings,
.graphiql-container .graphiql-tab-button,
.graphiql-container .graphiql-tab-add,
.graphiql-container .graphiql-tab-strip-action,
.graphiql-container .graphiql-toolbar-button {
  min-block-size: 44px; min-inline-size: 44px;
}
.graphiql-container .graphiql-toggle-editor-tools,
.graphiql-container .graphiql-transport-upgrade-banner-link,
.graphiql-container .graphiql-transport-upgrade-banner-dismiss {
  min-block-size: 44px; min-inline-size: 44px;
}
.graphiql-container .graphiql-footer a {
  display: inline-flex; min-block-size: 44px; align-items: center;
}
.graphiql-container a,
.graphiql-container a:visited,
.graphiql-container .graphiql-transport-upgrade-banner-link,
.graphiql-container .graphiql-transport-upgrade-banner-link:visited {
  color: var(--palette-primary); text-decoration: underline; text-underline-offset: 0.15em;
}
.graphiql-container .graphiql-transport-upgrade-banner {
  background: var(--palette-surface); color: var(--palette-foreground);
}
.graphiql-container .graphiql-response-header {
  block-size: auto; flex-wrap: wrap; max-inline-size: 100%; min-block-size: 44px; min-inline-size: 0;
}
.graphiql-container .graphiql-segmented-control { flex-wrap: wrap; max-inline-size: 100%; min-inline-size: 0; }
.graphiql-container .graphiql-response-header-spacer { min-inline-size: 0; }
.graphiql-container .monaco-editor,
.graphiql-container .monaco-editor .monaco-editor-background,
.graphiql-container .monaco-editor .margin {
  background: var(--palette-background); color: var(--palette-foreground); direction: ltr;
}
.graphiql-container .monaco-editor .mtk1,
.graphiql-container .monaco-editor .mtk17 { color: var(--palette-foreground) !important; }
.graphiql-container .monaco-editor .mtk7 { color: var(--palette-info) !important; }
.graphiql-container .monaco-editor .mtk26 { color: var(--palette-error) !important; }
@media (min-width: 768px) {
  .graphiql-container .graphiql-session-row { flex-direction: row; }
  .graphiql-container .graphiql-editor-column, .graphiql-container .graphiql-response-column {
    flex: 1 1 50%; inline-size: 50%; min-block-size: 0;
  }
}
.graphiql-container .topBar, .graphiql-container .CodeMirror-gutters,
.graphiql-container .doc-explorer-title, .graphiql-container .history-title {
  background: var(--palette-surface-alt); border-bottom: 1px solid var(--palette-border);
}
.graphiql-container .title, .graphiql-container .CodeMirror,
.graphiql-container .result-window, .graphiql-container .history-contents,
.graphiql-container .doc-explorer, .graphiql-container .doc-type-description {
  background: var(--palette-background); color: var(--palette-foreground);
}
.graphiql-container .CodeMirror-linenumber, .cm-s-graphiql .cm-comment { color: var(--palette-muted); }
.graphiql-container .CodeMirror-cursor { border-left-color: var(--palette-foreground); }
.graphiql-container .CodeMirror-selected { background: var(--palette-surface); }
.graphiql-container .execute-button { background: var(--palette-success); color: var(--palette-background); border: none; }
.graphiql-container .execute-button:hover { background: var(--palette-info); }
.graphiql-container .toolbar-button, .graphiql-container input, .graphiql-container select {
  background: var(--palette-surface); color: var(--palette-foreground); border: 1px solid var(--palette-border);
}
.graphiql-container .toolbar-button:hover { background: var(--palette-border); }
.graphiql-container input:focus, .graphiql-container select:focus { border-color: var(--palette-primary); outline: none; }
.cm-s-graphiql .cm-property, .cm-s-graphiql .cm-type, .graphiql-container .field-name { color: var(--palette-info); }
.cm-s-graphiql .cm-keyword, .graphiql-container .doc-category-title { color: var(--palette-primary); }
.cm-s-graphiql .cm-def, .cm-s-graphiql .cm-attribute, .graphiql-container .type-name { color: var(--palette-success); }
.cm-s-graphiql .cm-variable, .cm-s-graphiql .cm-punctuation { color: var(--palette-foreground); }
.cm-s-graphiql .cm-string, .graphiql-container .arg-name { color: var(--palette-warning); }
.cm-s-graphiql .cm-number { color: var(--palette-accent); }
.graphiql-container .result-window .CodeMirror-scroll { background: var(--palette-background); }
.graphiql-container .doc-explorer { border-left: 1px solid var(--palette-border); }
.graphiql-container .history-title { color: var(--palette-foreground); }
`
