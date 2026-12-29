package server

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"html"
	"image/png"
	"io"
	"net/url"
	"regexp"
	"strings"

	"github.com/apimgr/scourli/src/common/output"
	xhtml "golang.org/x/net/html"
)

var svgPathPattern = regexp.MustCompile(`^[MmZzLlHhVvCcSsQqTtAa0-9eE+.,\-\s]+$`)
var svgPointsPattern = regexp.MustCompile(`^[0-9eE+.,\-\s]+$`)

var answerAllowedElements = map[string]struct{}{
	"a": {}, "audio": {}, "b": {}, "blockquote": {}, "br": {}, "button": {}, "caption": {}, "code": {}, "data": {}, "dd": {}, "details": {}, "div": {}, "dl": {}, "dt": {}, "em": {},
	"fieldset": {}, "form": {}, "h1": {}, "h2": {}, "h3": {}, "h4": {}, "h5": {}, "h6": {}, "hr": {}, "i": {}, "img": {}, "input": {}, "label": {}, "legend": {}, "li": {}, "meter": {}, "nav": {}, "ol": {}, "option": {}, "output": {}, "section": {},
	"p": {}, "polyline": {}, "pre": {}, "select": {}, "small": {}, "s": {}, "span": {}, "strong": {}, "sub": {}, "summary": {}, "sup": {}, "svg": {}, "table": {}, "tbody": {}, "td": {},
	"th": {}, "thead": {}, "time": {}, "tr": {}, "u": {}, "ul": {},
}

var answerDropElements = map[string]struct{}{
	"foreignobject": {}, "iframe": {}, "math": {}, "object": {}, "script": {}, "style": {}, "template": {}, "use": {},
}

var answerAllowedDataAttributes = map[string]struct{}{
	"data-action": {}, "data-chmod-calculator": {}, "data-chmod-command": {}, "data-chmod-digit": {},
	"data-chmod-octal": {}, "data-chmod-symbolic": {}, "data-chmod-warning": {}, "data-color-copy": {},
	"data-color-names": {}, "data-color-value": {}, "data-copy": {}, "data-copy-target": {}, "data-count": {}, "data-duration": {},
	"data-js-copy": {}, "data-man-copy": {}, "data-man-search": {}, "data-max": {}, "data-min": {},
	"data-note": {}, "data-page-direction": {}, "data-password-set": {}, "data-password-widget": {},
	"data-permission": {}, "data-principal": {}, "data-query": {}, "data-random-kind": {}, "data-type": {},
	"data-uuid-format": {},
}

func sanitizeAnswerHTML(source string) string {
	document, err := xhtml.Parse(strings.NewReader(source))
	if err != nil {
		return html.EscapeString(source)
	}
	var output strings.Builder
	var render func(*xhtml.Node)
	render = func(node *xhtml.Node) {
		switch node.Type {
		case xhtml.TextNode:
			output.WriteString(html.EscapeString(node.Data))
		case xhtml.ElementNode:
			if _, drop := answerDropElements[node.Data]; drop {
				return
			}
			if node.Data == "img" && !nodeHasSafeAnswerImage(node) {
				return
			}
			if _, allowed := answerAllowedElements[node.Data]; allowed {
				output.WriteByte('<')
				output.WriteString(node.Data)
				imageClassWritten := false
				for _, attribute := range node.Attr {
					value, keep := safeAnswerAttribute(node.Data, attribute.Key, attribute.Val)
					if keep {
						if node.Data == "img" && strings.EqualFold(attribute.Key, "class") {
							value = answerImageClasses(value)
							imageClassWritten = true
						}
						fmt.Fprintf(&output, ` %s="%s"`, attribute.Key, html.EscapeString(value))
					}
				}
				if node.Data == "img" && !imageClassWritten {
					output.WriteString(` class="direct-content-image"`)
				}
				if node.Data == "a" {
					output.WriteString(` rel="noopener noreferrer nofollow ugc"`)
				}
				output.WriteByte('>')
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				render(child)
			}
			if _, allowed := answerAllowedElements[node.Data]; allowed && !answerVoidElement(node.Data) {
				output.WriteString("</" + node.Data + ">")
			}
		case xhtml.DocumentNode:
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				render(child)
			}
		}
	}
	render(document)
	return output.String()
}

func answerImageClasses(value string) string {
	classes := strings.Fields(value)
	for _, class := range classes {
		if class == "direct-content-image" {
			return strings.Join(classes, " ")
		}
	}
	return strings.TrimSpace(strings.Join(append(classes, "direct-content-image"), " "))
}

func nodeHasSafeAnswerImage(node *xhtml.Node) bool {
	for _, attribute := range node.Attr {
		if strings.EqualFold(attribute.Key, "src") {
			return safeAnswerImage(attribute.Val)
		}
	}
	return false
}

func answerVoidElement(name string) bool {
	switch name {
	case "br", "hr", "img", "input":
		return true
	default:
		return false
	}
}

func safeAnswerAttribute(element, name, value string) (string, bool) {
	name = strings.ToLower(name)
	switch {
	case strings.HasPrefix(name, "on"), name == "style", name == "srcdoc", name == "xmlns", name == "xmlns:xlink":
		return "", false
	case strings.HasPrefix(name, "aria-"):
		return value, name == "aria-label" || name == "aria-hidden" || name == "aria-current" || name == "aria-live" || name == "aria-valuetext"
	case strings.HasPrefix(name, "data-"):
		_, allowed := answerAllowedDataAttributes[name]
		return output.SanitizeString(value, "data"), allowed
	}
	switch name {
	case "class", "id", "role", "title", "tabindex", "name", "value", "type", "for", "placeholder", "min", "max", "step", "minlength", "maxlength", "pattern", "size", "rows", "cols", "wrap", "accept", "autocomplete", "inputmode", "width", "height", "alt", "download", "datetime", "open", "selected", "checked", "disabled", "multiple", "required", "readonly", "reversed", "start", "colspan", "rowspan", "scope":
		return value, true
	case "href":
		if element == "a" && safeAnswerSVGData(value) {
			return value, true
		}
		if element == "a" && safeAnswerLink(value) {
			return output.SanitizeString(value, "url"), true
		}
	case "src":
		if element == "img" && safeAnswerImage(value) {
			return output.SanitizeString(value, "url"), true
		}
		if element == "audio" && safeAnswerAudioSource(value) {
			return output.SanitizeString(value, "url"), true
		}
	case "controls":
		return "", element == "audio"
	case "preload":
		return value, element == "audio" && value == "none"
	case "action":
		if element == "form" && safeAnswerFormAction(value) {
			return output.SanitizeString(value, "url"), true
		}
	case "method":
		method := strings.ToLower(value)
		return method, element == "form" && (method == "get" || method == "post")
	case "enctype":
		value = strings.ToLower(value)
		return value, element == "form" && (value == "application/x-www-form-urlencoded" || value == "multipart/form-data")
	case "target":
		return value, element == "a" && (value == "_blank" || value == "_self")
	case "fill":
		return value, (element == "polyline" || element == "path") && (value == "none" || safeAnswerColor(value))
	case "stroke":
		return value, element == "path" && safeAnswerColor(value)
	case "stroke-width":
		return value, element == "path" && svgNumber(value)
	case "points":
		return value, element == "polyline" && svgPointsPattern.MatchString(value)
	case "d":
		return value, element == "path" && svgPathPattern.MatchString(value)
	case "viewbox":
		return value, element == "svg" && svgPointsPattern.MatchString(value)
	case "focusable":
		return value, element == "svg" && (value == "true" || value == "false")
	default:
		return "", false
	}
	return "", false
}

func safeAnswerLink(value string) bool {
	if safeAnswerSVGData(value) {
		return true
	}
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.User != nil || strings.HasPrefix(value, "//") {
		return false
	}
	if parsed.Scheme == "" {
		return true
	}
	return (strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https")) && parsed.Host != ""
}

func safeAnswerSVGData(value string) bool {
	const prefix = "data:image/svg+xml;base64,"
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(strings.ToLower(trimmed), prefix) {
		return false
	}
	encoded := trimmed[len(prefix):]
	if len(encoded) == 0 || len(encoded) > 2*1024*1024 {
		return false
	}
	source, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return false
	}
	decoder := xml.NewDecoder(bytes.NewReader(source))
	stack := make([]string, 0, 4)
	rootSeen := false
	for {
		token, decodeErr := decoder.Token()
		if decodeErr != nil {
			return decodeErr == io.EOF && rootSeen && len(stack) == 0
		}
		switch value := token.(type) {
		case xml.StartElement:
			name := value.Name.Local
			if !rootSeen {
				if name != "svg" {
					return false
				}
				rootSeen = true
			} else if name != "rect" && name != "path" && name != "image" {
				return false
			}
			for _, attribute := range value.Attr {
				key, val := attribute.Name.Local, attribute.Value
				switch {
				case name == "svg" && key == "xmlns" && val == "http://www.w3.org/2000/svg":
				case name == "svg" && key == "viewBox" && svgPointsPattern.MatchString(val):
				case name == "svg" && key == "shape-rendering" && val == "crispEdges":
				case (name == "rect" || name == "image") && (key == "x" || key == "y" || key == "width" || key == "height") && svgNumber(val):
				case name == "rect" && key == "width" && val == "100%":
				case name == "rect" && key == "height" && val == "100%":
				case (name == "rect" || name == "path") && key == "fill" && safeAnswerColor(val):
				case name == "path" && key == "d" && len(val) <= 2*1024*1024 && svgPathPattern.MatchString(val):
				case name == "image" && key == "href" && safeAnswerImage(val):
				case name == "image" && key == "preserveAspectRatio" && val == "xMidYMid meet":
				default:
					return false
				}
			}
			stack = append(stack, name)
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1] != value.Name.Local {
				return false
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if strings.TrimSpace(string(value)) != "" {
				return false
			}
		default:
			return false
		}
	}
}

func safeAnswerFormAction(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	return err == nil && parsed.Scheme == "" && parsed.Host == "" && parsed.User == nil && !strings.HasPrefix(value, "//")
}

func safeAnswerImage(value string) bool {
	trimmed := strings.TrimSpace(value)
	const pngPrefix = "data:image/png;base64,"
	if strings.HasPrefix(strings.ToLower(trimmed), pngPrefix) {
		encoded := trimmed[len(pngPrefix):]
		if len(encoded) == 0 || len(encoded) > 2*1024*1024 {
			return false
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return false
		}
		config, err := png.DecodeConfig(bytes.NewReader(data))
		return err == nil && config.Width > 0 && config.Height > 0 && config.Width <= 2048 && config.Height <= 2048
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.User != nil || strings.HasPrefix(value, "//") {
		return false
	}
	if parsed.Scheme == "" {
		return true
	}
	return (strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https")) && parsed.Host != ""
}

func safeAnswerAudioSource(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	return err == nil && parsed.Scheme == "" && parsed.Host == "" && parsed.User == nil && parsed.Path == "/direct/audio" && !strings.HasPrefix(value, "//")
}

func safeAnswerColor(value string) bool {
	if len(value) != 7 || value[0] != '#' {
		return false
	}
	for _, digit := range value[1:] {
		if (digit < '0' || digit > '9') && (digit < 'a' || digit > 'f') && (digit < 'A' || digit > 'F') {
			return false
		}
	}
	return true
}

func svgNumber(value string) bool {
	return svgPointsPattern.MatchString(value)
}
