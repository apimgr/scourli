package direct

import (
	"context"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	localizedformat "github.com/apimgr/scourli/src/common/format"

	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/version"
)

// SlangHandler handles slang:{term} queries
// Uses Urban Dictionary API for definitions
type SlangHandler struct {
	client *http.Client
}

// NewSlangHandler creates a new slang handler
func NewSlangHandler() *SlangHandler {
	return &SlangHandler{
		client: commonhttputil.RetryingClient(&http.Client{Timeout: 10 * time.Second}),
	}
}

func (h *SlangHandler) Type() AnswerType {
	return AnswerTypeSlang
}

// urbanDictionaryResponse represents the Urban Dictionary API response
type urbanDictionaryResponse struct {
	List []urbanDictionaryEntry `json:"list"`
}

type urbanDictionaryEntry struct {
	Definition  string `json:"definition"`
	Permalink   string `json:"permalink"`
	ThumbsUp    int    `json:"thumbs_up"`
	ThumbsDown  int    `json:"thumbs_down"`
	Author      string `json:"author"`
	Word        string `json:"word"`
	DefID       int    `json:"defid"`
	CurrentVote string `json:"current_vote"`
	WrittenOn   string `json:"written_on"`
	Example     string `json:"example"`
}

func (h *SlangHandler) HandleDirectQuery(ctx context.Context, term string) (*Answer, error) {
	lang := LangFromContext(ctx)
	term = strings.TrimSpace(term)
	apiURL := fmt.Sprintf("https://api.urbandictionary.com/v0/define?term=%s", url.QueryEscape(term))
	if term == "" {
		apiURL = "https://api.urbandictionary.com/v0/random"
	}

	req, err := requestid.NewRequestWithContext(ctx, "GET", apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", version.ServerUserAgent())
	req.Header.Set("Accept", "application/json")

	resp, err := h.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch slang definition: %w", err)
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return &Answer{
			Type:        AnswerTypeSlang,
			Term:        term,
			Title:       fmt.Sprintf("slang: %s", term),
			Description: i18n.T(lang, "direct.failed_to_fetch_definition"),
			Content:     fmt.Sprintf("<p>Failed to fetch definition for <code>%s</code>. Status: %d</p>", escapeHTML(term), resp.StatusCode),
			Error:       "fetch_error",
		}, nil
	}

	var data urbanDictionaryResponse
	if err := decodeBoundedJSON(resp.Body, 2<<20, &data); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	if len(data.List) == 0 {
		return &Answer{
			Type:        AnswerTypeSlang,
			Term:        term,
			Title:       fmt.Sprintf("slang: %s", term),
			Description: i18n.T(lang, "direct.no_definition_found"),
			Content:     fmt.Sprintf("<p>No slang definition found for <code>%s</code>.</p><p>Try a different spelling or check if it's a newer term.</p>", escapeHTML(term)),
			Error:       "not_found",
		}, nil
	}

	// Sort by thumbs up (popularity)
	sort.Slice(data.List, func(i, j int) bool {
		return data.List[i].ThumbsUp > data.List[j].ThumbsUp
	})

	// Take top 5 definitions
	maxDefs := 5
	if len(data.List) < maxDefs {
		maxDefs = len(data.List)
	}
	topDefs := data.List[:maxDefs]

	// Build HTML content
	htmlContent := h.formatSlangHTML(term, topDefs, lang)
	relatedTerms := relatedSlangTerms(term, topDefs)

	// Prepare data for JSON response
	definitions := make([]map[string]interface{}, len(topDefs))
	for i, def := range topDefs {
		definitions[i] = map[string]interface{}{
			"definition":  def.Definition,
			"example":     def.Example,
			"thumbs_up":   def.ThumbsUp,
			"thumbs_down": def.ThumbsDown,
			"author":      def.Author,
			"written_on":  def.WrittenOn,
			"permalink":   def.Permalink,
		}
	}

	return &Answer{
		Type:        AnswerTypeSlang,
		Term:        term,
		Title:       fmt.Sprintf("slang: %s", topDefs[0].Word),
		Description: truncateText(cleanBrackets(topDefs[0].Definition), 150),
		Content:     htmlContent,
		Source:      "Urban Dictionary",
		SourceURL:   fmt.Sprintf("https://www.urbandictionary.com/define.php?term=%s", url.QueryEscape(term)),
		Data: map[string]interface{}{
			"word":             topDefs[0].Word,
			"definition_count": len(data.List),
			"definitions":      definitions,
			"related_terms":    relatedTerms,
		},
	}, nil
}

func relatedSlangTerms(term string, defs []urbanDictionaryEntry) []string {
	seen := make(map[string]struct{})
	terms := make([]string, 0)
	primaryTerms := map[string]struct{}{strings.ToLower(strings.TrimSpace(term)): {}}
	if len(defs) > 0 {
		primaryTerms[strings.ToLower(strings.TrimSpace(defs[0].Word))] = struct{}{}
	}

	for _, def := range defs {
		for _, text := range []string{def.Definition, def.Example} {
			for start := 0; start < len(text); {
				open := strings.IndexByte(text[start:], '[')
				if open < 0 {
					break
				}
				start += open + 1
				close := strings.IndexByte(text[start:], ']')
				if close < 0 {
					break
				}
				related := strings.TrimSpace(text[start : start+close])
				start += close + 1
				normalized := strings.ToLower(related)
				if related == "" {
					continue
				}
				if _, ok := primaryTerms[normalized]; ok {
					continue
				}
				if _, ok := seen[normalized]; ok {
					continue
				}
				seen[normalized] = struct{}{}
				terms = append(terms, related)
			}
		}
	}
	return terms
}

// formatSlangHTML formats slang definitions as HTML
func (h *SlangHandler) formatSlangHTML(term string, defs []urbanDictionaryEntry, languages ...string) string {
	lang := "en"
	if len(languages) > 0 && languages[0] != "" {
		lang = languages[0]
	}
	var html strings.Builder

	html.WriteString("<div class=\"slang-content\">")

	// Header with word
	if len(defs) > 0 {
		fmt.Fprintf(&html, "<h1>%s</h1>", escapeHTML(defs[0].Word))
	}

	// Definitions
	for i, def := range defs {
		html.WriteString("<div class=\"slang-definition\">")

		// Definition number and votes
		html.WriteString("<div class=\"def-header\">")
		fmt.Fprintf(&html, "<span class=\"def-number\">#%d</span>", i+1)
		fmt.Fprintf(&html, "<span class=\"def-votes\">👍 %d | 👎 %d</span>", def.ThumbsUp, def.ThumbsDown)
		html.WriteString("</div>")

		// Definition text (Urban Dictionary uses [brackets] for links)
		definition := formatUrbanDictionaryText(def.Definition)
		fmt.Fprintf(&html, "<p class=\"definition\">%s</p>", definition)

		// Example if present
		if def.Example != "" {
			example := formatUrbanDictionaryText(def.Example)
			fmt.Fprintf(&html, "<blockquote class=\"example\">%s</blockquote>", example)
		}

		// Metadata
		html.WriteString("<div class=\"def-meta\">")
		fmt.Fprintf(&html, "<span class=\"author\">by %s</span>", escapeHTML(def.Author))
		if def.WrittenOn != "" {
			// Parse and format date
			if t, err := time.Parse("2006-01-02T15:04:05.000Z", def.WrittenOn); err == nil {
				fmt.Fprintf(&html, "<span class=\"date\">%s</span>", localizedformat.FormatDateInZone(t, lang, time.UTC))
			}
		}
		html.WriteString("</div>")

		html.WriteString("</div>")
	}

	if relatedTerms := relatedSlangTerms(term, defs); len(relatedTerms) > 0 {
		html.WriteString("<h2>Related slang terms</h2><ul class=\"related-terms\">")
		for _, related := range relatedTerms {
			fmt.Fprintf(&html, "<li><a href=\"/search?q=slang:%s\">%s</a></li>", url.QueryEscape(related), escapeHTML(related))
		}
		html.WriteString("</ul>")
	}

	html.WriteString("</div>")
	return html.String()
}

// formatUrbanDictionaryText formats Urban Dictionary text
// Urban Dictionary uses [word] to link to other definitions
func formatUrbanDictionaryText(text string) string {
	// Escape HTML first
	text = escapeHTML(text)

	// Convert [word] to links
	// Simple approach: replace [word] with linked version
	result := strings.Builder{}
	i := 0
	for i < len(text) {
		if text[i] == '[' {
			// Find closing bracket
			end := strings.Index(text[i:], "]")
			if end > 1 {
				word := text[i+1 : i+end]
				link := fmt.Sprintf("<a href=\"/search?q=slang:%s\" class=\"slang-link\">%s</a>",
					url.QueryEscape(word), word)
				result.WriteString(link)
				i = i + end + 1
				continue
			}
		}
		result.WriteByte(text[i])
		i++
	}

	// Convert newlines to <br>
	return strings.ReplaceAll(result.String(), "\n", "<br>")
}

// cleanBrackets removes Urban Dictionary bracket notation
func cleanBrackets(text string) string {
	result := strings.Builder{}
	inBracket := false
	for _, c := range text {
		if c == '[' {
			inBracket = true
			continue
		}
		if c == ']' {
			inBracket = false
			continue
		}
		if !inBracket || c != '[' && c != ']' {
			result.WriteRune(c)
		}
	}
	return result.String()
}

// truncateText truncates text to maxLen, adding ellipsis if needed
func truncateText(text string, maxLen int) string {
	text = strings.ReplaceAll(text, "\n", " ")
	text = strings.ReplaceAll(text, "\r", "")
	if len(text) <= maxLen {
		return text
	}
	return text[:maxLen-3] + "..."
}
