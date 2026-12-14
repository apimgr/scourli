package server

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
)

var (
	cssLiteralSize      = regexp.MustCompile(`(?i)(?:^|[^\w-])(?:\d*\.)?\d+(?:px|rem|em|ex|ch|cap|ic|lh|rlh|vh|vw|vmin|vmax|svh|svw|lvh|lvw|dvh|dvw|pt|pc|cm|mm|in|ms|s)(?:\b|$)`)
	cssLiteralColor     = regexp.MustCompile(`(?i)(#[0-9a-f]{3,8}\b|\b(?:rgb|hsl)a?\s*\()`)
	cssNamedColor       = regexp.MustCompile(`(?i)\b(?:black|white|red|green|blue|yellow|purple|orange|gray|grey|silver|maroon|navy|teal|olive|lime|aqua|fuchsia)\b`)
	cssSelectorClass    = regexp.MustCompile(`\.([a-zA-Z_][a-zA-Z0-9_-]*)`)
	cssSelectorID       = regexp.MustCompile(`#([a-zA-Z_][a-zA-Z0-9_-]*)`)
	cssTypeSelector     = regexp.MustCompile(`(?:^|[\s>+~])([a-zA-Z][a-zA-Z0-9-]*)`)
	cssPhysicalProperty = regexp.MustCompile(`^(?:(?:scroll-)?(?:margin|padding)|border)-(?:top|right|bottom|left)(?:-|$)|^(?:top|right|bottom|left|inset)$`)
)

// TestAuthoredStylesheetsFollowCSSArchitecture parses every hand-written
// stylesheet named by AI.md PART 16. Vendor files and generated themes are
// intentionally absent from this list.
func TestAuthoredStylesheetsFollowCSSArchitecture(t *testing.T) {
	files := []string{"common.css", "components.css", "public.css"}
	catalog, err := cssClassCatalog()
	if err != nil {
		t.Fatalf("load CSS component catalog: %v", err)
	}
	for _, name := range files {
		name := name
		t.Run(name, func(t *testing.T) {
			data, err := GetStaticFile("css/" + name)
			if err != nil {
				t.Fatalf("read embedded stylesheet: %v", err)
			}
			if len(data) == 0 {
				t.Fatal("embedded stylesheet is empty")
			}
			if name == "common.css" && !bytes.HasPrefix(data, []byte("@layer reset, tokens, base, components, pages, utilities;")) {
				t.Error("common.css must declare the canonical cascade layer order first")
			}
			if name == "components.css" && !bytes.HasPrefix(data, []byte("@layer components {")) {
				t.Error("components.css must start in the components layer")
			}
			if name == "public.css" && !bytes.HasPrefix(data, []byte("@layer pages {")) {
				t.Error("public.css must start in the pages layer")
			}
			lintStylesheet(t, name, data, catalog)
		})
	}
}

func cssClassCatalog() (map[string]bool, error) {
	ai, err := os.ReadFile("../../AI.md")
	if err != nil {
		return nil, err
	}
	idea, err := os.ReadFile("../../IDEA.md")
	if err != nil {
		return nil, err
	}
	catalog := make(map[string]bool)
	aiText := string(ai)
	for _, section := range [][2]string{
		{"### Layout primitives", "### Utilities"},
		{"### Utilities", "### Component catalog"},
		{"### Component catalog", "### Feature components and exempt CSS"},
		{"### Feature components and exempt CSS", "### Icons and SVG"},
		{"### Icons and SVG", "### Themes, direction, motion and contrast"},
		{"### Themes, direction, motion and contrast", "## CSS — Font Family Variables"},
		{"## UI Components", "## Import/Export UI Convention"},
	} {
		allowExamples := section[0] == "### Icons and SVG" || section[0] == "### Themes, direction, motion and contrast" || section[0] == "## UI Components"
		if err := addCSSCatalogSection(catalog, aiText, section[0], section[1], allowExamples); err != nil {
			return nil, err
		}
	}
	if err := addCSSCatalogSection(catalog, string(idea), "### UI components", "### Data Models", false); err != nil {
		return nil, err
	}
	for _, prefix := range []string{"page-"} {
		catalog[prefix+"*"] = true
	}
	for _, class := range []string{
		"theme-dark", "theme-light", "theme-auto", "font-size-small", "font-size-medium", "font-size-large",
		"results-density-comfortable", "is-active", "is-loading",
	} {
		catalog[class] = true
	}
	for _, step := range []string{"0", "1", "2", "3", "4", "6", "8"} {
		catalog["mt-"+step] = true
		catalog["mb-"+step] = true
	}
	for _, step := range []string{"1", "2", "3", "4", "6"} {
		catalog["gap-"+step] = true
	}
	return catalog, nil
}

func addCSSCatalogSection(catalog map[string]bool, document, start, end string, allowExamples bool) error {
	startIndex := strings.Index(document, start)
	if startIndex < 0 {
		return fmt.Errorf("CSS catalog section %q is missing", start)
	}
	endIndex := strings.Index(document[startIndex+len(start):], end)
	if endIndex < 0 {
		return fmt.Errorf("CSS catalog section boundary %q is missing", end)
	}
	section := document[startIndex : startIndex+len(start)+endIndex]
	for _, line := range strings.Split(section, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "|") || allowExamples {
			for _, class := range cssSelectorClass.FindAllStringSubmatch(line, -1) {
				catalog[class[1]] = true
			}
		}
		if allowExamples {
			for _, classAttr := range regexp.MustCompile(`\bclass="([^"]+)"`).FindAllStringSubmatch(line, -1) {
				for _, class := range strings.Fields(classAttr[1]) {
					class = strings.Trim(class, "{}")
					if class != "" && !strings.Contains(class, "{{") {
						catalog[class] = true
					}
				}
			}
		}
	}
	if start == "### Component catalog" {
		rows := strings.Split(section, "\n")
		variantPattern := regexp.MustCompile(`(?:--|-)[a-z][a-z0-9-]*`)
		for _, row := range rows {
			cells := strings.Split(row, "|")
			if len(cells) < 5 {
				continue
			}
			blocks := cssSelectorClass.FindAllStringSubmatch(cells[2], -1)
			if len(blocks) == 0 {
				continue
			}
			base := blocks[0][1]
			for _, variant := range variantPattern.FindAllString(cells[3], -1) {
				catalog[base+variant] = true
			}
			for _, size := range strings.Fields(cells[4]) {
				size = strings.Trim(size, "`,")
				if size == "sm" || size == "lg" || size == "xl" {
					catalog[base+"-"+size] = true
				}
			}
		}
	}
	return nil
}

func lintStylesheet(t *testing.T, file string, data []byte, catalog map[string]bool) {
	t.Helper()
	p := css.NewParser(parse.NewInput(bytes.NewReader(data)), false)
	type frame struct{ kind, value string }
	var stack []frame
	var selectors []string
	var violations []string
	add := func(format string, args ...any) { violations = append(violations, fmt.Sprintf(format, args...)) }
	for {
		gt, _, raw := p.Next()
		if gt == css.ErrorGrammar {
			if err := p.Err(); err != nil && err.Error() != "EOF" {
				add("parse error: %v", err)
			}
			break
		}
		values := parserValues(p.Values())
		switch gt {
		case css.BeginAtRuleGrammar:
			value := strings.TrimSpace(string(raw) + values)
			stack = append(stack, frame{kind: "at", value: value})
		case css.EndAtRuleGrammar:
			if len(stack) > 0 && stack[len(stack)-1].kind == "at" {
				stack = stack[:len(stack)-1]
			}
		case css.BeginRulesetGrammar:
			selector := strings.TrimSpace(values)
			if selector == "" {
				selector = strings.TrimSpace(string(raw))
			}
			selectors = append(selectors, selector)
			layer, media := "", ""
			for _, entry := range stack {
				if entry.kind != "at" {
					continue
				}
				if strings.HasPrefix(entry.value, "@layer") {
					layer = strings.TrimSpace(strings.TrimPrefix(entry.value, "@layer"))
				}
				if strings.HasPrefix(entry.value, "@media") {
					media += " " + entry.value
				}
			}
			if layer == "" {
				add("unlayered selector %q", selector)
			}
			lintSelector(add, file, layer, selector, catalog)
		case css.EndRulesetGrammar:
			if len(selectors) > 0 {
				selectors = selectors[:len(selectors)-1]
			}
		case css.DeclarationGrammar, css.CustomPropertyGrammar:
			property := strings.ToLower(strings.TrimSpace(string(raw)))
			value := strings.TrimSpace(values)
			selector := ""
			if len(selectors) > 0 {
				selector = selectors[len(selectors)-1]
			}
			layer := ""
			for _, entry := range stack {
				if entry.kind == "at" && strings.HasPrefix(entry.value, "@layer") {
					layer = strings.TrimSpace(strings.TrimPrefix(entry.value, "@layer"))
				}
			}
			if property == "" {
				continue
			}
			physicalHeightException := selector == "body" && property == "min-height" && value == "100dvh"
			if cssPhysicalProperty.MatchString(property) && property != "overflow-x" && property != "overflow-y" && !physicalHeightException {
				add("physical property %q in %q", property, selector)
			}
			if (property == "text-align" && (value == "left" || value == "right")) ||
				((property == "float" || property == "clear") && (value == "left" || value == "right")) {
				add("physical direction value %q for %s in %q", value, property, selector)
			}
			if strings.Contains(value, "!important") {
				allowed := false
				for _, entry := range stack {
					allowed = allowed || (entry.kind == "at" && (strings.HasPrefix(entry.value, "@media print") || strings.Contains(entry.value, "prefers-reduced-motion")))
				}
				if !allowed {
					add("!important outside print/reduced-motion in %q", selector)
				}
			}
			if strings.HasPrefix(property, "--") {
				if layer != "tokens" && (cssLiteralSize.MatchString(value) || cssColorValue(value)) {
					add("literal in non-token custom property %s: %q in %q", property, value, selector)
				}
				continue
			}
			if layer != "tokens" && cssLiteralSize.MatchString(value) && cssTokenBoundProperty(property) && !cssTokenKeywordValue(value) {
				add("literal size in %s value %q in %q", property, value, selector)
			}
			if layer != "tokens" && cssColorProperty(property) && cssColorValue(value) {
				add("literal color in %s value %q in %q", property, value, selector)
			}
		}
	}
	if err := p.Err(); err != nil && err.Error() != "EOF" {
		add("parser ended with error: %v", err)
	}
	if len(violations) > 0 {
		t.Errorf("%s CSS architecture violations:\n  %s", file, strings.Join(violations, "\n  "))
	}
}

func cssTokenBoundProperty(property string) bool {
	if cssColorProperty(property) {
		return true
	}
	if property == "font-size" || property == "gap" || property == "row-gap" || property == "column-gap" || property == "border-radius" {
		return true
	}
	for _, prefix := range []string{"margin", "padding", "border-"} {
		if strings.HasPrefix(property, prefix) && (prefix != "border-" || strings.Contains(property, "radius")) {
			return true
		}
	}
	return false
}

func cssColorProperty(property string) bool {
	if strings.HasSuffix(property, "-color") {
		return true
	}
	switch property {
	case "color", "background", "border", "outline", "box-shadow", "text-shadow", "fill", "stroke", "caret-color", "text-decoration-color", "column-rule":
		return true
	default:
		return false
	}
}

func cssColorValue(value string) bool {
	return cssLiteralColor.MatchString(value) || cssNamedColor.MatchString(value)
}

func parserValues(tokens []css.Token) string {
	var b strings.Builder
	for _, token := range tokens {
		b.Write(token.Data)
	}
	return b.String()
}

func cssTokenKeywordValue(value string) bool {
	if value == "" {
		return true
	}
	for _, part := range strings.Fields(strings.ToLower(value)) {
		switch strings.Trim(part, ",") {
		case "0", "auto", "inherit", "initial", "unset", "revert", "normal", "none":
		default:
			return false
		}
	}
	return true
}

func lintSelector(add func(string, ...any), file, layer, selector string, catalog map[string]bool) {
	for _, id := range cssSelectorID.FindAllStringSubmatch(selector, -1) {
		add("ID selector #%s in %q", id[1], selector)
	}
	for _, class := range cssSelectorClass.FindAllStringSubmatch(selector, -1) {
		isCataloged := catalog[class[1]] || (catalog["page-*"] && strings.HasPrefix(class[1], "page-"))
		if !isCataloged {
			add("uncataloged class .%s in %q", class[1], selector)
		}
	}
	if layer == "components" {
		for _, group := range strings.Split(selector, ",") {
			a, b, c := cssSpecificity(strings.TrimSpace(group))
			if a > 0 || b > 4 || (b == 4 && c > 1) {
				add("component selector specificity (%d,%d,%d) exceeds (0,4,1): %q", a, b, c, group)
			}
			if bareDescendant := forbiddenBareDescendant(group); bareDescendant != "" {
				add("bare element %q descends from a generic or foreign component in %q", bareDescendant, group)
			}
		}
	}
	if file == "components.css" {
		for _, class := range cssSelectorClass.FindAllStringSubmatch(selector, -1) {
			if strings.HasPrefix(class[1], "swagger-") || strings.HasPrefix(class[1], "graphiql-") || class[1] == "wrapper" || class[1] == "opblock" {
				continue
			}
		}
	}
}

func cssSpecificity(selector string) (ids, classes, elements int) {
	selector = regexp.MustCompile(`:where\([^)]*\)`).ReplaceAllString(selector, " ")
	ids = len(cssSelectorID.FindAllString(selector, -1))
	classes = len(cssSelectorClass.FindAllString(selector, -1)) + strings.Count(selector, "[")
	for _, match := range regexp.MustCompile(`:{1,2}[a-zA-Z-]+`).FindAllString(selector, -1) {
		if strings.HasPrefix(match, "::") {
			elements++
		} else if match != ":not" && match != ":is" && match != ":has" && match != ":where" {
			classes++
		}
	}
	withoutClasses := cssSelectorClass.ReplaceAllString(selector, " ")
	withoutPseudo := regexp.MustCompile(`:{1,2}[a-zA-Z-]+(?:\([^)]*\))?`).ReplaceAllString(withoutClasses, " ")
	for _, match := range cssTypeSelector.FindAllStringSubmatch(withoutPseudo, -1) {
		if match[1] != "not" && match[1] != "is" && match[1] != "where" && match[1] != "has" {
			elements++
		}
	}
	return
}

func forbiddenBareDescendant(selector string) string {
	parts := regexp.MustCompile(`\s+`).Split(strings.TrimSpace(selector), -1)
	if len(parts) < 2 {
		return ""
	}
	subject := strings.Trim(parts[len(parts)-1], ">+~")
	if !regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]*$`).MatchString(subject) {
		return ""
	}
	parents := cssSelectorClass.FindAllStringSubmatch(strings.Join(parts[:len(parts)-1], " "), -1)
	if len(parents) > 0 {
		owned := map[string]map[string]bool{
			"info-list":    {"dt": true, "dd": true},
			"data-table":   {"th": true, "td": true},
			"node-list":    {"li": true},
			"toggle":       {"input": true, "label": true},
			"section-card": {"pre": true},
		}
		parent := parents[len(parents)-1][1]
		if owned[parent][subject] {
			return ""
		}
	}
	return subject
}

func TestCommonCSSUsesSharedThemePalettes(t *testing.T) {
	css, err := GetStaticFile("css/common.css")
	if err != nil {
		t.Fatalf("GetStaticFile(common.css) error = %v", err)
	}
	text := string(css)
	for _, expected := range []string{
		"--palette-background: #282a36",
		"--palette-accent: #ffb3d9",
		"--palette-background: #ffffff",
		"--palette-primary: #0969da",
		"--color-bg: var(--palette-background)",
	} {
		if !strings.Contains(text, expected) {
			t.Errorf("generated common.css is missing %q", expected)
		}
	}
	if strings.Contains(text, "__DARK_") || strings.Contains(text, "__LIGHT_") {
		t.Fatal("generated common.css contains unresolved palette markers")
	}
}

func TestIllustrationsUseResponsiveSizes(t *testing.T) {
	css, err := GetStaticFile("css/components.css")
	if err != nil {
		t.Fatalf("GetStaticFile(components.css) error = %v", err)
	}
	for _, rule := range []string{
		".illustration {",
		"width: min(100%, var(--measure));",
		"height: auto;",
		"object-fit: contain;",
	} {
		if !strings.Contains(string(css), rule) {
			t.Errorf("components.css is missing responsive homepage logo rule %q", rule)
		}
	}
}

func TestCSSMediaQueriesUseNamedMobileFirstBreakpoints(t *testing.T) {
	files := []string{
		"static/css/common.css",
		"static/css/components.css",
		"static/css/public.css",
	}
	labels := map[string]string{"640px": "sm", "768px": "md", "1024px": "lg", "1280px": "xl"}
	query := regexp.MustCompile(`^\s*@media\s*\(min-width:\s*(\d+px)\)\s*\{\s*$`)
	for _, file := range files {
		t.Run(file, func(t *testing.T) {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("read stylesheet: %v", err)
			}
			lines := strings.Split(string(data), "\n")
			lastWidth := 0
			for index, line := range lines {
				trimmed := strings.TrimSpace(line)
				if !strings.HasPrefix(trimmed, "@media") || strings.Contains(trimmed, "prefers-color-scheme") || strings.Contains(trimmed, "prefers-reduced-motion") || strings.Contains(trimmed, "display-mode") || strings.HasPrefix(trimmed, "@media print") {
					continue
				}
				match := query.FindStringSubmatch(line)
				if match == nil {
					t.Errorf("line %d uses a noncanonical viewport query: %s", index+1, trimmed)
					continue
				}
				label, ok := labels[match[1]]
				if !ok {
					t.Errorf("line %d uses unsupported breakpoint %q", index+1, match[1])
					continue
				}
				width, err := strconv.Atoi(strings.TrimSuffix(match[1], "px"))
				if err != nil {
					t.Fatalf("parse breakpoint width %q: %v", match[1], err)
				}
				if width < lastWidth {
					t.Errorf("line %d breaks ascending named-breakpoint order: %s follows %dpx", index+1, match[1], lastWidth)
				}
				lastWidth = width
				if index == 0 || strings.TrimSpace(lines[index-1]) != "/* "+label+" */" {
					t.Errorf("line %d must have the named %s breakpoint comment immediately above it", index+1, label)
				}
			}
		})
	}
}

func TestProjectStylesheetsDeclareAndUseCascadeLayers(t *testing.T) {
	files := []struct {
		path, prefix string
	}{
		{"static/css/common.css", "@layer reset, tokens, base, components, pages, utilities;"},
		{"static/css/components.css", "@layer components {"},
		{"static/css/public.css", "@layer pages {"},
	}
	for _, file := range files {
		data, err := os.ReadFile(file.path)
		if err != nil {
			t.Fatalf("read stylesheet %s: %v", file.path, err)
		}
		if !strings.HasPrefix(string(data), file.prefix) {
			t.Errorf("%s must start with %q", file.path, file.prefix)
		}
		if !strings.HasSuffix(strings.TrimSpace(string(data)), "}") {
			t.Errorf("%s must close its declared layer", file.path)
		}
	}
}

func TestComponentLayoutUsesContainerQueries(t *testing.T) {
	data, err := os.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(data)
	for _, required := range []string{
		".section-card {\n  container-type: inline-size;",
		"background: var(--color-bg-card);",
		".section-card--flush { padding-block: var(--space-0); padding-inline: var(--space-0); }",
		"grid-template-columns: repeat(auto-fit, minmax(min(var(--grid-min, 16rem), 100%), 1fr));",
		".component-gallery { container-type: inline-size; }",
		"@container (min-width: 40rem)",
		".component-gallery__contexts { grid-template-columns: repeat(2, minmax(0, 1fr)); }",
		".cookie-banner {\n    container-type: inline-size;",
		".calendar-result { container-type: inline-size; }",
		"@container (min-width: 30rem)",
	} {
		if !strings.Contains(css, required) {
			t.Errorf("components.css is missing container-query rule %q", required)
		}
	}
	if strings.Contains(css, "@media (min-width: 768px) {\n  .component-gallery__contexts") {
		t.Error("component gallery layout must adapt to its container, not the viewport")
	}

	componentData, err := os.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	componentCSS := string(componentData)
	for _, required := range []string{
		".search-history {\n    container-type: inline-size;",
		"@container (min-width: 40rem) {\n    .search-history-heading",
		".search-box {\n    container-type: inline-size;",
		"@container (min-width: 30rem) {\n    .autocomplete-dropdown",
		".instant-answer-content { container-type: inline-size; }",
		"@container (min-width: 40rem) {\n    .instant-answer-content .weather-forecast-item",
		".wiki-content { container-type: inline-size; }",
		"container: widgets / inline-size;",
		"@container widgets (min-width: 40rem)",
		".widget {\n    container-type: inline-size;",
		".advanced-search-modal {\n    container-type: inline-size;",
	} {
		if !strings.Contains(componentCSS, required) {
			t.Errorf("components.css is missing container-query rule %q", required)
		}
	}
}

func TestProjectCSSLayersUseRequiredFileOrder(t *testing.T) {
	common, err := os.ReadFile("static/css/common.css")
	if err != nil {
		t.Fatal(err)
	}
	components, err := os.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	public, err := os.ReadFile("static/css/public.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		name string
		data []byte
		want string
	}{
		{"common", common, "@layer reset, tokens, base, components, pages, utilities;"},
		{"components", components, "@layer components {"},
		{"public", public, "@layer pages {"},
	} {
		if !strings.HasPrefix(string(check.data), check.want) {
			t.Errorf("%s.css must begin with %q", check.name, check.want)
		}
		if !strings.HasSuffix(strings.TrimSpace(string(check.data)), "}") {
			t.Errorf("%s.css does not close its declared layer", check.name)
		}
	}
}

func TestHomepageUsesOnlyDeclaredData(t *testing.T) {
	template, err := os.ReadFile("template/page/index.tmpl")
	if err != nil {
		t.Fatalf("read homepage template: %v", err)
	}
	text := string(template)
	if strings.Contains(text, "class=\"illustration\"") || strings.Contains(text, "home-features") {
		t.Fatal("homepage contains content outside the declared homepage model")
	}
}

func TestSVGsWithoutDimensionsUseTheIconScale(t *testing.T) {
	css, err := GetStaticFile("css/common.css")
	if err != nil {
		t.Fatalf("GetStaticFile(common.css) error = %v", err)
	}
	text := string(css)
	for _, rule := range []string{
		"@layer tokens",
		"--icon-md: 1.25rem;",
		"@layer base",
		"svg:not([width]):not([height]) {",
		"width: var(--icon-md);",
		"height: var(--icon-md);",
	} {
		if !strings.Contains(text, rule) {
			t.Errorf("common.css is missing SVG default sizing rule %q", rule)
		}
	}
}

func TestToastProgressUsesConfiguredStylesheetVariables(t *testing.T) {
	data, err := os.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(data)
	for _, required := range []string{
		".toast-success .toast-progress",
		".toast-info .toast-progress",
		"animation-duration: var(--toast-duration, 3s)",
		".toast-warning .toast-progress",
		"animation-duration: var(--toast-duration-warning, 5s)",
	} {
		if !strings.Contains(css, required) {
			t.Errorf("components stylesheet is missing configured toast rule %q", required)
		}
	}
	javascript, err := os.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"const TOAST_DURATIONS = Object.freeze({",
		"success: configuredToastDuration(toastContainer && toastContainer.dataset.toastDuration, 3000)",
		"warning: configuredToastDuration(toastContainer && toastContainer.dataset.toastWarningDuration, 5000)",
		"const duration = TOAST_DURATIONS[type] ?? TOAST_DURATIONS.info",
	} {
		if !strings.Contains(string(javascript), required) {
			t.Errorf("app.js is missing configured toast duration rule %q", required)
		}
	}
}
