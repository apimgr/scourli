package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	stdhtml "html"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/health"
	xhtml "golang.org/x/net/html"
)

func (s *Server) operatorHTML(r *http.Request, name string) template.HTML {
	page := NewPageData(s.config, "", name)
	if overlay, ok := httputil.OverlayURLFromRequest(r); ok {
		page.OverlayURL = overlay
	}
	page.Lang = i18n.RequestLanguage(r)
	if s.torService != nil && s.torService.IsRunning() {
		page.OnionAddress = health.PublishedHostname(s.config.Server.Tor.Expose, s.torService.GetOnionAddress())
	}
	if s.i2pManager != nil && s.i2pManager.IsRunning() {
		page.I2PAddress = health.PublishedHostname(s.config.Server.I2P.Expose, s.i2pManager.EepsiteAddress())
	}
	return loadOperatorHTML(name, page.Lang, *page)
}

const maxOperatorContentBytes = 256 << 10

var operatorContentPreviewLog = struct {
	sync.Mutex
	seen map[string]struct{}
}{seen: make(map[string]struct{})}

func resetOperatorContentPreviewLog() {
	operatorContentPreviewLog.Lock()
	operatorContentPreviewLog.seen = make(map[string]struct{})
	operatorContentPreviewLog.Unlock()
}

func operatorHTMLExists(name, lang string, page PageData) bool {
	if name != "header" && name != "about" && name != "privacy" && name != "terms" && name != "footer" {
		return false
	}
	_, ok := configuredOperatorContent(name, lang, page)
	return ok
}

func loadOperatorHTML(name, lang string, page PageData) template.HTML {
	if name != "header" && name != "about" && name != "privacy" && name != "terms" && name != "footer" {
		return ""
	}
	if entry, ok := configuredOperatorContent(name, lang, page); ok {
		rawContents := entry.body
		contents := expandOperatorVariables(entry.body, page)
		switch entry.format {
		case "md":
			contents = string(markdownToHTML(contents))
		case "txt":
			contents = operatorTextHTML(contents)
		}
		result := sanitizeOperatorHTMLWithOverlay(contents, name == "header" || name == "footer", operatorContentHeadingFloor(name), page.OverlayURL)
		logOperatorContentPreview(name, rawContents, contents, string(result))
		return result
	}
	return ""
}

func logOperatorContentPreview(name, raw, processed, sanitized string) {
	if name != "footer" {
		return
	}
	digest := sha256.Sum256([]byte(raw))
	key := name + ":" + hex.EncodeToString(digest[:])
	operatorContentPreviewLog.Lock()
	if _, ok := operatorContentPreviewLog.seen[key]; ok {
		operatorContentPreviewLog.Unlock()
		return
	}
	operatorContentPreviewLog.seen[key] = struct{}{}
	operatorContentPreviewLog.Unlock()
	slog.Info("operator footer sanitization preview", "raw_input", raw, "sanitized_output", sanitized)
	if processed != sanitized {
		slog.Warn("branding.content.footer was sanitized", "key", "branding.content.footer")
	}
}

type resolvedOperatorContent struct {
	format string
	body   string
}

func configuredOperatorContent(name, lang string, page PageData) (resolvedOperatorContent, bool) {
	if page.Config == nil {
		return resolvedOperatorContent{}, false
	}
	entry, ok := page.Config.Branding.Content[name]
	if !ok {
		return resolvedOperatorContent{}, false
	}
	format := strings.ToLower(strings.TrimSpace(entry.Format))
	if format == "" {
		format = "md"
		if name == "header" || name == "footer" {
			format = "html"
		}
	}
	if name == "header" || name == "footer" {
		if format != "html" {
			slog.Warn("operator content ignored", "key", "branding.content."+name, "reason", "header and footer require html format")
			return resolvedOperatorContent{}, false
		}
	} else if format != "md" && format != "html" && format != "txt" {
		slog.Warn("operator content ignored", "key", "branding.content."+name, "reason", "unsupported format")
		return resolvedOperatorContent{}, false
	}
	body := resolveOperatorBody(entry.Body, lang)
	if len(body) > maxOperatorContentBytes {
		slog.Warn("operator content ignored", "key", "branding.content."+name, "reason", "body exceeds 256 KiB")
		return resolvedOperatorContent{}, false
	}
	if strings.TrimSpace(body) == "" {
		return resolvedOperatorContent{}, false
	}
	return resolvedOperatorContent{format: format, body: body}, true
}

func resolveOperatorBody(body any, lang string) string {
	switch value := body.(type) {
	case string:
		return value
	case map[string]any:
		if localized, ok := value[lang].(string); ok && strings.TrimSpace(localized) != "" {
			return localized
		}
		if fallback, ok := value["default"].(string); ok {
			return fallback
		}
	case map[any]any:
		if localized, ok := value[lang].(string); ok && strings.TrimSpace(localized) != "" {
			return localized
		}
		if fallback, ok := value["default"].(string); ok {
			return fallback
		}
	}
	return ""
}

func operatorTextHTML(contents string) string {
	paragraphs := strings.Split(strings.TrimSpace(contents), "\n\n")
	var output strings.Builder
	for _, paragraph := range paragraphs {
		paragraph = strings.TrimSpace(paragraph)
		if paragraph == "" {
			continue
		}
		output.WriteString("<p>")
		output.WriteString(strings.ReplaceAll(stdhtml.EscapeString(paragraph), "\n", "<br>"))
		output.WriteString("</p>")
	}
	return output.String()
}

func operatorContentHeadingFloor(name string) int {
	if name == "about" || name == "privacy" || name == "terms" {
		return 3
	}
	return 0
}

func sanitizeOperatorHTML(source string, strict bool) template.HTML {
	return sanitizeOperatorHTMLWithHeadingFloor(source, strict, 0)
}

func sanitizeOperatorHTMLWithHeadingFloor(source string, strict bool, headingFloor int) template.HTML {
	return sanitizeOperatorHTMLWithOverlay(source, strict, headingFloor, httputil.OverlayURL{})
}

func sanitizeOperatorHTMLWithOverlay(source string, strict bool, headingFloor int, overlay httputil.OverlayURL) template.HTML {
	document, err := xhtml.Parse(strings.NewReader(source))
	if err != nil {
		return template.HTML(stdhtml.EscapeString(source))
	}
	if headingFloor > 0 {
		relevelOperatorHeadings(document, headingFloor)
	}
	var output strings.Builder
	var render func(*xhtml.Node)
	render = func(node *xhtml.Node) {
		switch node.Type {
		case xhtml.TextNode:
			output.WriteString(stdhtml.EscapeString(node.Data))
		case xhtml.ElementNode:
			if node.Data == "script" || node.Data == "style" || node.Data == "iframe" || node.Data == "object" || node.Data == "svg" || node.Data == "math" || node.Data == "form" || node.Data == "input" || node.Data == "button" || node.Data == "textarea" || node.Data == "select" {
				return
			}
			outputElement := node.Data
			if len(outputElement) == 2 && outputElement[0] == 'h' && outputElement[1] >= '1' && outputElement[1] <= '6' && int(outputElement[1]-'0') < headingFloor {
				outputElement = "h" + strconv.Itoa(headingFloor)
			}
			plainOverlayLink := node.Data == "a" && overlay.Kind != "" && !operatorLinkStaysOnOverlay(node, overlay)
			if operatorAllowedElement(node.Data, strict) && !plainOverlayLink {
				output.WriteByte('<')
				output.WriteString(outputElement)
				for _, attribute := range node.Attr {
					value, keep := operatorAllowedOverlayAttribute(node.Data, attribute.Key, attribute.Val, strict, overlay)
					if keep {
						fmt.Fprintf(&output, " %s=\"%s\"", attribute.Key, stdhtml.EscapeString(value))
					}
				}
				if node.Data == "a" {
					output.WriteString(` rel="noopener noreferrer nofollow ugc"`)
				}
				output.WriteByte('>')
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				render(child)
			}
			if operatorAllowedElement(node.Data, strict) && !plainOverlayLink && node.Data != "br" && node.Data != "hr" && node.Data != "img" {
				output.WriteString("</" + outputElement + ">")
			}
		case xhtml.DocumentNode:
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				render(child)
			}
		}
	}
	render(document)
	return template.HTML(output.String())
}

func operatorLinkStaysOnOverlay(node *xhtml.Node, overlay httputil.OverlayURL) bool {
	for _, attribute := range node.Attr {
		if !strings.EqualFold(attribute.Key, "href") {
			continue
		}
		value := strings.TrimSpace(attribute.Val)
		parsed, err := url.Parse(value)
		if err != nil || !safeOperatorLinkURL(value, false) {
			return false
		}
		if parsed.Scheme == "" && parsed.Host == "" {
			return true
		}
		return strings.EqualFold(parsed.Hostname(), overlay.Host)
	}
	return true
}

func operatorAllowedOverlayAttribute(element, name, value string, strict bool, overlay httputil.OverlayURL) (string, bool) {
	if element == "a" && strings.EqualFold(name, "href") && overlay.Kind != "" && !strings.Contains(strings.ToLower(value), "/server/contact") {
		parsed, err := url.Parse(strings.TrimSpace(value))
		if err == nil && parsed.Hostname() != "" && strings.EqualFold(parsed.Hostname(), overlay.Host) && safeOperatorLinkURL(value, false) {
			return value, true
		}
	}
	return operatorAllowedAttribute(element, name, value, strict)
}

func relevelOperatorHeadings(root *xhtml.Node, floor int) {
	minimum := 7
	var headings []*xhtml.Node
	var collect func(*xhtml.Node)
	collect = func(node *xhtml.Node) {
		if node.Type == xhtml.ElementNode && len(node.Data) == 2 && node.Data[0] == 'h' && node.Data[1] >= '1' && node.Data[1] <= '6' {
			level := int(node.Data[1] - '0')
			if level < minimum {
				minimum = level
			}
			headings = append(headings, node)
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			collect(child)
		}
	}
	collect(root)
	if len(headings) == 0 {
		return
	}
	previous := floor - 1
	for _, heading := range headings {
		level := int(heading.Data[1] - '0')
		releveled := floor + level - minimum
		if releveled > previous+1 {
			releveled = previous + 1
		}
		if releveled > 6 {
			releveled = 6
		}
		heading.Data = "h" + strconv.Itoa(releveled)
		previous = releveled
	}
}

func operatorAllowedElement(name string, strict bool) bool {
	allowed := map[string]bool{
		"a": true, "blockquote": true, "br": true, "code": true, "del": true,
		"em": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
		"hr": true, "li": true, "ol": true, "p": true, "pre": true, "strong": true,
		"table": true, "tbody": true, "td": true, "th": true, "thead": true, "tr": true,
		"ul": true, "div": true, "span": true, "img": true, "b": true, "i": true,
		"u": true, "s": true, "small": true, "dl": true, "dt": true, "dd": true, "sup": true, "sub": true,
	}
	if strict {
		return map[string]bool{
			"p": true, "br": true, "span": true, "div": true, "strong": true, "b": true,
			"em": true, "i": true, "u": true, "s": true, "small": true,
			"h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
			"ul": true, "ol": true, "li": true, "a": true, "img": true,
		}[name]
	}
	return allowed[name]
}

func operatorAllowedAttribute(element, name, value string, strict bool) (string, bool) {
	switch name {
	case "class", "id":
		return value, true
	case "title":
		return value, element == "a" || element == "img"
	case "target":
		return value, element == "a" && (value == "_blank" || value == "_self")
	case "rel":
		return value, false
	case "alt", "width", "height":
		return value, element == "img"
	case "src":
		return value, element == "img" && safeOperatorImageURL(value, strict)
	case "href":
		if element != "a" || !safeOperatorLinkURL(value, strict) || strings.Contains(strings.ToLower(value), "/server/contact") {
			return "", false
		}
		return value, true
	default:
		return "", false
	}
}

func safeOperatorLinkURL(value string, strict bool) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.User != nil || strings.EqualFold(parsed.Scheme, "javascript") || strings.EqualFold(parsed.Scheme, "data") {
		return false
	}
	if strict {
		return strings.EqualFold(parsed.Scheme, "https") || parsed.Scheme == "" && !strings.HasPrefix(value, "//") || strings.HasPrefix(value, "#")
	}
	return strings.EqualFold(parsed.Scheme, "https") || strings.EqualFold(parsed.Scheme, "http") || parsed.Scheme == "" && !strings.HasPrefix(value, "//") || strings.HasPrefix(value, "#")
}

func safeOperatorImageURL(value string, strict bool) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.User != nil {
		return false
	}
	if strict {
		return strings.EqualFold(parsed.Scheme, "https") || parsed.Scheme == "" && !strings.HasPrefix(value, "//")
	}
	return strings.EqualFold(parsed.Scheme, "https") || strings.EqualFold(parsed.Scheme, "data") || parsed.Scheme == "" && !strings.HasPrefix(value, "//")
}

func expandOperatorVariables(contents string, page PageData) string {
	values := map[string]string{
		"{current_year}":    fmt.Sprint(time.Now().Year()),
		"{project_name}":    config.ProjectName,
		"{project_org}":     config.ProjectOrg,
		"{project_version}": version.Version,
		"{build_datetime}":  page.BuildDate,
		"{onion_address}":   page.OnionAddress,
		"{i2p_address}":     page.I2PAddress,
	}
	for variable, value := range values {
		contents = strings.ReplaceAll(contents, variable, value)
	}
	return contents
}
