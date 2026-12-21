package swagger

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/apimgr/scourli/src/common/theme"
)

func getSwaggerThemeCSS(mode string) string {
	switch mode {
	case "light":
		return swaggerLightTheme
	case "auto":
		return swaggerDarkTheme +
			"\n@media (prefers-color-scheme: light) {\n" +
			theme.CSSPaletteVariables(":root", theme.ThemePaletteLight) + "}\n"
	default:
		return swaggerDarkTheme
	}
}

// ThemeCSS returns the self-hosted Swagger UI theme for the visitor's selected mode.
func ThemeCSS(mode string) string { return getSwaggerThemeCSS(mode) }

// ThemeCSSVersion returns a stable URL stamp for the generated theme stylesheet.
func ThemeCSSVersion(mode string) string {
	digest := sha256.Sum256([]byte(ThemeCSS(mode)))
	return hex.EncodeToString(digest[:])
}

var (
	swaggerDarkTheme  = theme.CSSPaletteVariables(":root", theme.ThemePaletteDark) + swaggerThemeCSS
	swaggerLightTheme = theme.CSSPaletteVariables(":root", theme.ThemePaletteLight) + swaggerThemeCSS
)

const swaggerThemeCSS = `
.swagger-ui,
.swagger-ui .wrapper,
.swagger-ui .information-container,
.swagger-ui .opblock-tag-section,
.swagger-ui .responses-wrapper {
  background: var(--palette-background);
  color: var(--palette-foreground);
}
.swagger-ui .topbar,
.swagger-ui .scheme-container,
.swagger-ui .opblock,
.swagger-ui .model-box,
.swagger-ui .model-container,
.swagger-ui .models-control {
  background: var(--palette-surface);
  color: var(--palette-foreground);
}
.swagger-ui .topbar { border-block-end: var(--border-width) solid var(--palette-border); }
.swagger-ui .info .title,
.swagger-ui .info .title small,
.swagger-ui .info p,
.swagger-ui .info li,
.swagger-ui .opblock-tag,
.swagger-ui .opblock-tag small,
.swagger-ui .opblock-summary-description,
.swagger-ui .opblock .opblock-summary-description,
.swagger-ui .opblock .opblock-summary-path,
.swagger-ui .opblock .opblock-summary-path__deprecated,
.swagger-ui .opblock .opblock-summary-operation-id,
.swagger-ui .opblock-description-wrapper,
.swagger-ui .opblock .opblock-description-wrapper,
.swagger-ui .opblock-external-docs-wrapper,
.swagger-ui .opblock .opblock-external-docs-wrapper,
.swagger-ui .opblock-title_normal,
.swagger-ui .opblock .opblock-title_normal,
.swagger-ui .opblock .opblock-section-header > label,
.swagger-ui .opblock-section-header h4,
.swagger-ui .opblock .opblock-section-header h4,
.swagger-ui .responses-inner .response-col_status,
.swagger-ui .responses-inner .response-col_description,
.swagger-ui .responses-inner .response-col_links,
.swagger-ui .parameter__name,
.swagger-ui .parameter__in,
.swagger-ui .parameter__type,
.swagger-ui .parameter__deprecated,
.swagger-ui .response-col_status,
.swagger-ui .response-col_description,
.swagger-ui .response-col_links,
.swagger-ui .model,
.swagger-ui .model-title,
.swagger-ui .model-toggle,
.swagger-ui .model-box-control,
.swagger-ui .models-control,
.swagger-ui .tab li,
.swagger-ui .tab li.active,
.swagger-ui .tab li.active h4,
.swagger-ui .tab li.active h4 span,
.swagger-ui .opblock .tab li.active,
.swagger-ui .opblock .tab li.active h4,
.swagger-ui .opblock .tab li.active h4 span,
.swagger-ui .markdown p,
.swagger-ui .markdown li,
.swagger-ui .markdown code,
.swagger-ui .opblock .markdown,
.swagger-ui .opblock .markdown p,
.swagger-ui .opblock .markdown li,
.swagger-ui .opblock .markdown code,
.swagger-ui .servers-title,
.swagger-ui .server-url,
.swagger-ui .servers > label,
.swagger-ui .auth-wrapper label,
.swagger-ui .dialog-ux .modal-ux-content,
.swagger-ui .dialog-ux .modal-ux-header h3 {
  color: var(--palette-foreground);
}
.swagger-ui .info .title small,
.swagger-ui .opblock-section-header,
.swagger-ui .tab li.active,
.swagger-ui .opblock .tab li.active,
.swagger-ui .responses-inner h4,
.swagger-ui .responses-inner h5,
.swagger-ui .parameter__extension,
.swagger-ui .model-box-control:focus-visible {
  background: var(--palette-surface-alt);
}
.swagger-ui .opblock { border-color: var(--palette-border); }
.swagger-ui .opblock.opblock-get { border-color: var(--palette-info); }
.swagger-ui .opblock.opblock-get .opblock-summary-method { background: var(--palette-info); color: var(--palette-background); }
.swagger-ui .opblock.opblock-post { border-color: var(--palette-success); }
.swagger-ui .opblock.opblock-post .opblock-summary-method { background: var(--palette-success); color: var(--palette-background); }
.swagger-ui .opblock.opblock-put { border-color: var(--palette-warning); }
.swagger-ui .opblock.opblock-put .opblock-summary-method { background: var(--palette-warning); color: var(--palette-background); }
.swagger-ui .opblock.opblock-delete { border-color: var(--palette-error); }
.swagger-ui .opblock.opblock-delete .opblock-summary-method { background: var(--palette-error); color: var(--palette-background); }
.swagger-ui .opblock.opblock-patch { border-color: var(--palette-primary); }
.swagger-ui .opblock.opblock-patch .opblock-summary-method { background: var(--palette-primary); color: var(--palette-background); }
.swagger-ui .opblock-summary,
.swagger-ui .opblock-summary-control { color: var(--palette-foreground); }
.swagger-ui .opblock .opblock-summary {
  flex-wrap: wrap;
  min-inline-size: 0;
}
.swagger-ui .opblock .opblock-summary-control {
  display: flex;
  flex: 1 1 0;
  inline-size: auto;
  min-inline-size: 0;
  max-inline-size: 100%;
  text-align: start;
}
.swagger-ui .opblock .opblock-summary .view-line-link.copy-to-clipboard {
  flex: 0 0 auto;
  margin-inline-start: auto;
}
.swagger-ui input,
.swagger-ui input[type],
.swagger-ui textarea,
.swagger-ui select,
.swagger-ui option,
.swagger-ui .model-box-control,
.swagger-ui .models-control {
  background-color: var(--palette-surface);
  color: var(--palette-foreground);
  border-color: var(--palette-border);
}
.swagger-ui input:focus-visible,
.swagger-ui textarea:focus-visible,
.swagger-ui select:focus-visible,
.swagger-ui button:focus-visible,
.swagger-ui a:focus-visible,
.swagger-ui [role="button"]:focus-visible {
  outline: var(--border-width-strong) solid var(--palette-primary);
  outline-offset: var(--space-1);
}
.swagger-ui .btn {
  min-block-size: var(--tap-target);
  min-inline-size: var(--tap-target);
  background: var(--palette-surface-alt);
  color: var(--palette-foreground);
  border: var(--border-width) solid var(--palette-border);
}
.swagger-ui .btn:hover { background: var(--palette-surface); color: var(--palette-foreground); }
.swagger-ui .btn.execute { background: var(--palette-success); color: var(--palette-background); }
.swagger-ui .btn.execute:hover { background: var(--palette-info); color: var(--palette-background); }
.swagger-ui .opblock-summary-control,
.swagger-ui .models-control,
.swagger-ui .model-box-control,
.swagger-ui .tab button,
.swagger-ui .authorization__btn,
.swagger-ui .auth-btn-wrapper button,
.swagger-ui button {
  min-block-size: var(--tap-target);
  min-inline-size: var(--tap-target);
}
.swagger-ui .models-control,
.swagger-ui .model-box-control { border: var(--border-width) solid var(--palette-border); }
.swagger-ui .models-control:hover,
.swagger-ui .model-box-control:hover { background: var(--palette-surface-alt); color: var(--palette-foreground); }
.swagger-ui .models-control svg,
.swagger-ui .model-box-control svg,
.swagger-ui .opblock-control-arrow svg { fill: currentColor; }
.swagger-ui .scheme-container,
.swagger-ui .model-box { border: var(--border-width) solid var(--palette-border); }
.swagger-ui section.models,
.swagger-ui table tbody tr td { border-color: var(--palette-border); }
.swagger-ui table thead tr th,
.swagger-ui table thead tr td { color: var(--palette-foreground); border-block-end-color: var(--palette-border); }
.swagger-ui .parameter__name.required span { color: var(--palette-error); }
.swagger-ui .parameter__type { color: var(--palette-info); }
.swagger-ui .prop-type { color: var(--palette-info); }
.swagger-ui .prop-format { color: var(--palette-muted); }
.swagger-ui .markdown a,
.swagger-ui a,
.swagger-ui .info a,
.swagger-ui a:visited,
.swagger-ui .info a:visited,
.swagger-ui a.nostyle,
.swagger-ui a.nostyle:visited,
.swagger-ui .url,
.swagger-ui .info .base-url { color: var(--palette-foreground); text-decoration: underline; text-underline-offset: 0.15em; }
.swagger-ui .version-stamp,
.swagger-ui .version-stamp > pre { border-color: var(--palette-border); background: var(--palette-surface-alt); color: var(--palette-foreground); }
.swagger-ui .errors-wrapper,
.swagger-ui .response .response-col_description__inner div.markdown { color: var(--palette-foreground); }
.swagger-ui .response-control-media-type__accept-message { color: var(--palette-muted); }
.swagger-ui .response .response-col_status,
.swagger-ui .response-col_status,
.swagger-ui .response-undocumented {
  background-color: var(--palette-surface-alt);
  color: var(--palette-foreground);
}
.swagger-ui pre,
.swagger-ui code,
.swagger-ui .highlight-code,
.swagger-ui .microlight {
  background-color: var(--palette-surface-alt);
  color: var(--palette-foreground);
}
.swagger-ui small:nth-child(1) > pre,
.swagger-ui .version-stamp > pre,
.swagger-ui .info .title small:nth-child(1) > pre,
.swagger-ui .info .title small.version-stamp > pre {
  background-color: var(--palette-surface-alt);
  color: var(--palette-foreground);
}
.swagger-ui .btn.authorize,
.swagger-ui .scheme-container .btn.authorize {
  display: inline-flex;
  min-block-size: var(--tap-target);
  min-inline-size: var(--tap-target);
  align-items: center;
  background: var(--palette-surface-alt);
  border-color: var(--palette-border);
  color: var(--palette-foreground);
  line-height: normal;
}
.swagger-ui .btn.authorize svg,
.swagger-ui .authorization__btn svg { color: currentColor; fill: currentColor; }
.swagger-ui .topbar .download-url-wrapper .download-url-button {
  min-block-size: var(--tap-target);
  min-inline-size: var(--tap-target);
  background: var(--palette-surface-alt);
  border-color: var(--palette-border);
  color: var(--palette-foreground);
}
.swagger-ui .topbar .download-url-button:hover {
  background: var(--palette-surface);
  color: var(--palette-foreground);
}
`
