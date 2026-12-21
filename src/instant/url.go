package instant

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/apimgr/scourli/src/common/i18n"
)

// URLHandler handles URL encoding/decoding and parsing
type URLHandler struct {
	patterns []*regexp.Regexp
}

func NewURLHandler() *URLHandler {
	return &URLHandler{
		patterns: []*regexp.Regexp{
			regexp.MustCompile(`(?i)^url\s+encode[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^url\s+decode[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^urlencode[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^urldecode[:\s]+(.+)$`),
			regexp.MustCompile(`(?i)^parse\s+url[:\s]+(.+)$`),
		},
	}
}

func (h *URLHandler) Name() string               { return "url" }
func (h *URLHandler) Patterns() []*regexp.Regexp { return h.patterns }

func (h *URLHandler) CanHandle(query string) bool {
	for _, p := range h.patterns {
		if p.MatchString(query) {
			return true
		}
	}
	return false
}

func (h *URLHandler) HandleInstantQuery(ctx context.Context, query string) (*Answer, error) {
	lowerQuery := strings.ToLower(query)
	isDecode := strings.Contains(lowerQuery, "decode")
	isParse := strings.Contains(lowerQuery, "parse")

	var text string
	for _, p := range h.patterns {
		if matches := p.FindStringSubmatch(query); len(matches) > 1 {
			text = matches[1]
			break
		}
	}

	if text == "" {
		return nil, nil
	}

	lang := LangFromContext(ctx)

	if isParse {
		parsed, err := url.Parse(text)
		if err != nil {
			return &Answer{
				Type:    AnswerTypeURL,
				Query:   query,
				Title:   i18n.T(lang, "instant.url_parser_title"),
				Content: i18n.T(lang, "instant.url_invalid"),
			}, nil
		}

		var content strings.Builder
		content.WriteString(urlParseRow("URL", text))
		content.WriteString(urlParseRow("Scheme", parsed.Scheme))
		content.WriteString(urlParseRow("Host", parsed.Host))
		content.WriteString(urlParseRow("Path", parsed.Path))
		if parsed.RawQuery != "" {
			content.WriteString(urlParseRow("Query", parsed.RawQuery))
		}
		if parsed.Fragment != "" {
			content.WriteString(urlParseRow("Fragment", parsed.Fragment))
		}

		return &Answer{
			Type:    AnswerTypeURL,
			Query:   query,
			Title:   i18n.T(lang, "instant.url_parser_title"),
			Content: content.String(),
		}, nil
	}

	var result, operation string
	if isDecode {
		decoded, err := url.QueryUnescape(text)
		if err != nil {
			result = text
		} else {
			result = decoded
		}
		operation = i18n.T(lang, "instant.url_operation_decoded")
	} else {
		result = url.QueryEscape(text)
		operation = i18n.T(lang, "instant.url_operation_encoded")
	}

	return &Answer{
		Type:    AnswerTypeURL,
		Query:   query,
		Title:   i18n.Tf(lang, "instant.url_operation_title", "operation", operation),
		Content: fmt.Sprintf("<strong class=\"instant-answer-emphasis\">Input:</strong> %s<br><br><strong class=\"instant-answer-emphasis\">%s:</strong> <code>%s</code> <button class=\"copy-btn\" data-js-copy data-copy=\"%s\">Copy</button>", escapeHTML(text), operation, escapeHTML(result), escapeHTML(result)),
	}, nil
}

func urlParseRow(label, value string) string {
	escaped := escapeHTML(value)
	return fmt.Sprintf(`<strong class="instant-answer-emphasis">%s:</strong> %s <button class="copy-btn" data-js-copy data-copy="%s">Copy</button><br>`, escapeHTML(label), escaped, escaped)
}
