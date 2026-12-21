package instant

import (
	"bufio"
	"context"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/version"
)

// AnswerTypeRFC is the answer type for RFC lookups
const AnswerTypeRFC AnswerType = "rfc"

// RFCHandler handles RFC (Request for Comments) document lookups
type RFCHandler struct {
	client   *http.Client
	patterns []*regexp.Regexp
}

// NewRFCHandler creates a new RFC handler
func NewRFCHandler() *RFCHandler {
	return &RFCHandler{
		client: commonhttputil.RetryingClient(&http.Client{Timeout: 15 * time.Second}),
		patterns: []*regexp.Regexp{
			regexp.MustCompile(`(?i)^rfc[:\s-]*(\d+)$`),
			regexp.MustCompile(`(?i)^rfc(\d+)$`),
		},
	}
}

func (h *RFCHandler) Name() string               { return "rfc" }
func (h *RFCHandler) Patterns() []*regexp.Regexp { return h.patterns }

func (h *RFCHandler) CanHandle(query string) bool {
	for _, p := range h.patterns {
		if p.MatchString(query) {
			return true
		}
	}
	return false
}

func (h *RFCHandler) HandleInstantQuery(ctx context.Context, query string) (*Answer, error) {
	// Extract RFC number from query
	var rfcNum string
	for _, p := range h.patterns {
		if matches := p.FindStringSubmatch(query); len(matches) > 1 {
			rfcNum = matches[1]
			break
		}
	}

	if rfcNum == "" {
		return nil, nil
	}

	lang := LangFromContext(ctx)

	// Pad RFC number if needed (RFC 1 -> RFC 0001)
	rfcNumInt, err := strconv.Atoi(rfcNum)
	if err != nil {
		return h.errorAnswer(query, rfcNum, lang, i18n.T(lang, "instant.rfc_invalid_number")), nil
	}

	// Fetch RFC document from IETF
	rfcURL := fmt.Sprintf("https://www.rfc-editor.org/rfc/rfc%d.txt", rfcNumInt)

	req, err := requestid.NewRequestWithContext(ctx, "GET", rfcURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", version.ServerUserAgent())

	resp, err := h.client.Do(req)
	if err != nil {
		return h.errorAnswer(query, rfcNum, lang, i18n.T(lang, "instant.rfc_connect_failed")), nil
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode == http.StatusNotFound {
		return h.errorAnswer(query, rfcNum, lang, i18n.Tf(lang, "instant.rfc_not_found", "number", rfcNum)), nil
	}

	if resp.StatusCode != http.StatusOK {
		return h.errorAnswer(query, rfcNum, lang, i18n.Tf(lang, "instant.rfc_bad_status", "status", resp.StatusCode)), nil
	}

	// Read and parse the RFC text (first few KB for metadata)
	limitedReader := io.LimitReader(resp.Body, 32*1024)
	content, err := io.ReadAll(limitedReader)
	if err != nil {
		return h.errorAnswer(query, rfcNum, lang, i18n.T(lang, "instant.rfc_read_failed")), nil
	}

	// Parse RFC metadata from header
	rfcInfo := h.parseRFCHeader(string(content))
	rfcInfo.Number = rfcNumInt

	// Build response content
	var htmlContent strings.Builder
	fmt.Fprintf(&htmlContent, "<strong class=\"instant-answer-emphasis\">RFC %d</strong><br><br>", rfcNumInt)

	if rfcInfo.Title != "" {
		fmt.Fprintf(&htmlContent, "<strong class=\"instant-answer-emphasis\">Title:</strong> %s<br><br>", escapeHTML(rfcInfo.Title))
	}

	if len(rfcInfo.Authors) > 0 {
		fmt.Fprintf(&htmlContent, "<strong class=\"instant-answer-emphasis\">Author(s):</strong> %s<br>", escapeHTML(strings.Join(rfcInfo.Authors, ", ")))
	}

	if rfcInfo.Date != "" {
		fmt.Fprintf(&htmlContent, "<strong class=\"instant-answer-emphasis\">Date:</strong> %s<br>", escapeHTML(rfcInfo.Date))
	}

	if rfcInfo.Status != "" {
		fmt.Fprintf(&htmlContent, "<strong class=\"instant-answer-emphasis\">Status:</strong> %s<br>", escapeHTML(rfcInfo.Status))
	}

	if rfcInfo.Category != "" {
		fmt.Fprintf(&htmlContent, "<strong class=\"instant-answer-emphasis\">Category:</strong> %s<br>", escapeHTML(rfcInfo.Category))
	}

	if len(rfcInfo.Obsoletes) > 0 {
		fmt.Fprintf(&htmlContent, "<strong class=\"instant-answer-emphasis\">Obsoletes:</strong> %s<br>", escapeHTML(strings.Join(rfcInfo.Obsoletes, ", ")))
	}

	if len(rfcInfo.Updates) > 0 {
		fmt.Fprintf(&htmlContent, "<strong class=\"instant-answer-emphasis\">Updates:</strong> %s<br>", escapeHTML(strings.Join(rfcInfo.Updates, ", ")))
	}

	htmlContent.WriteString("<br>")

	// Abstract (if found)
	if rfcInfo.Abstract != "" {
		abstractPreview := rfcInfo.Abstract
		if len(abstractPreview) > 500 {
			abstractPreview = abstractPreview[:500] + "..."
		}
		fmt.Fprintf(&htmlContent, "<strong class=\"instant-answer-emphasis\">Abstract:</strong><br>%s<br>", escapeHTML(abstractPreview))
	}

	// Links
	htmlContent.WriteString("<br><strong class=\"instant-answer-emphasis\">Links:</strong><br>")
	fmt.Fprintf(&htmlContent, "&bull; <a href=\"%s\" target=\"_blank\">Plain Text</a><br>", rfcURL)
	fmt.Fprintf(&htmlContent, "&bull; <a href=\"https://www.rfc-editor.org/info/rfc%d\" target=\"_blank\">RFC Info Page</a><br>", rfcNumInt)
	fmt.Fprintf(&htmlContent, "&bull; <a href=\"https://datatracker.ietf.org/doc/rfc%d/\" target=\"_blank\">IETF Datatracker</a><br>", rfcNumInt)

	return &Answer{
		Type:      AnswerTypeRFC,
		Query:     query,
		Title:     fmt.Sprintf("RFC %d: %s", rfcNumInt, rfcInfo.Title),
		Content:   htmlContent.String(),
		Source:    "IETF RFC Editor",
		SourceURL: fmt.Sprintf("https://www.rfc-editor.org/info/rfc%d", rfcNumInt),
		Data: map[string]interface{}{
			"rfc_number": rfcNumInt,
			"title":      rfcInfo.Title,
			"authors":    rfcInfo.Authors,
			"date":       rfcInfo.Date,
			"status":     rfcInfo.Status,
		},
	}, nil
}

type RFCInfo struct {
	Number    int
	Title     string
	Authors   []string
	Date      string
	Status    string
	Category  string
	Obsoletes []string
	Updates   []string
	Abstract  string
}

func (h *RFCHandler) parseRFCHeader(content string) RFCInfo {
	info := RFCInfo{}

	scanner := bufio.NewScanner(strings.NewReader(content))
	var lines []string
	lineCount := 0

	// Read first ~100 lines for header info
	for scanner.Scan() && lineCount < 100 {
		lines = append(lines, scanner.Text())
		lineCount++
	}

	// Parse header lines
	inAbstract := false
	var abstractLines []string

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		lowerLine := strings.ToLower(trimmed)

		// Detect abstract section
		if lowerLine == "abstract" {
			inAbstract = true
			continue
		}

		// End abstract on next major section
		if inAbstract {
			if isRFCSectionHeader(trimmed) && trimmed != "" {
				inAbstract = false
			} else if trimmed != "" {
				abstractLines = append(abstractLines, trimmed)
				if len(abstractLines) > 10 {
					inAbstract = false
				}
			}
		}

		// Look for title (usually a centered, non-empty line after header info)
		if info.Title == "" && i > 5 && i < 30 {
			// Title lines are often centered and substantial
			if len(trimmed) > 10 && !strings.Contains(lowerLine, "request for comments") &&
				!strings.Contains(lowerLine, "category:") &&
				!strings.Contains(lowerLine, "obsoletes:") &&
				!strings.Contains(lowerLine, "updates:") &&
				!strings.HasPrefix(lowerLine, "rfc") &&
				!containsMonth(lowerLine) {
				// Check if it looks like a title
				if isLikelyTitle(trimmed, lines, i) {
					info.Title = trimmed
				}
			}
		}

		// Parse metadata lines
		if strings.HasPrefix(lowerLine, "category:") {
			info.Category = strings.TrimSpace(strings.TrimPrefix(trimmed, "Category:"))
			info.Category = strings.TrimSpace(strings.TrimPrefix(info.Category, "category:"))
		}

		if strings.HasPrefix(lowerLine, "obsoletes:") {
			info.Obsoletes = parseRFCList(strings.TrimPrefix(trimmed, "Obsoletes:"))
		}

		if strings.HasPrefix(lowerLine, "updates:") {
			info.Updates = parseRFCList(strings.TrimPrefix(trimmed, "Updates:"))
		}

		// Look for date (month year pattern)
		if info.Date == "" && containsMonth(lowerLine) {
			datePattern := regexp.MustCompile(`(?i)(January|February|March|April|May|June|July|August|September|October|November|December)\s+\d{4}`)
			if match := datePattern.FindString(trimmed); match != "" {
				info.Date = match
			}
		}

		// Look for status
		if strings.Contains(lowerLine, "status of this memo") {
			// Next non-empty line might have status info
			for j := i + 1; j < len(lines) && j < i+5; j++ {
				statusLine := strings.TrimSpace(lines[j])
				if statusLine != "" {
					if strings.Contains(strings.ToLower(statusLine), "standards track") {
						info.Status = "Standards Track"
					} else if strings.Contains(strings.ToLower(statusLine), "informational") {
						info.Status = "Informational"
					} else if strings.Contains(strings.ToLower(statusLine), "experimental") {
						info.Status = "Experimental"
					} else if strings.Contains(strings.ToLower(statusLine), "best current practice") {
						info.Status = "Best Current Practice"
					} else if strings.Contains(strings.ToLower(statusLine), "historic") {
						info.Status = "Historic"
					}
					if info.Status != "" {
						break
					}
				}
			}
		}
	}

	// Set abstract
	if len(abstractLines) > 0 {
		info.Abstract = strings.Join(abstractLines, " ")
	}

	return info
}

func (h *RFCHandler) errorAnswer(query, rfcNum, lang, message string) *Answer {
	return &Answer{
		Type:      AnswerTypeRFC,
		Query:     query,
		Title:     fmt.Sprintf("%s: %s", i18n.T(lang, "instant.rfc_lookup_label"), rfcNum),
		Content:   fmt.Sprintf("<span class=\"error\">%s</span>", message),
		Source:    "IETF RFC Editor",
		SourceURL: "https://www.rfc-editor.org/",
	}
}

func containsMonth(s string) bool {
	months := []string{"january", "february", "march", "april", "may", "june",
		"july", "august", "september", "october", "november", "december"}
	s = strings.ToLower(s)
	for _, m := range months {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

func parseRFCList(s string) []string {
	s = strings.TrimSpace(s)
	parts := strings.Split(s, ",")
	var result []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	return result
}

func isRFCSectionHeader(line string) bool {
	// Common RFC section headers
	headers := []string{"abstract", "introduction", "table of contents",
		"status of this memo", "copyright notice", "terminology"}
	lower := strings.ToLower(strings.TrimSpace(line))
	for _, h := range headers {
		if lower == h {
			return true
		}
	}
	// Numbered section
	if matched, _ := regexp.MatchString(`^\d+\.?\s+\w+`, line); matched {
		return true
	}
	return false
}

func isLikelyTitle(line string, allLines []string, index int) bool {
	// Title is usually a substantial line that's centered or prominent
	if len(line) < 10 {
		return false
	}

	// In the standard RFC front-matter layout, the author/organization block
	// comes BEFORE the title and ends with a "Month YYYY" date line, while the
	// title itself is followed by a blank line and then a section header such
	// as "Status of this Memo" (never an author line or another date). So the
	// date line that precedes the title is checked first; skip blank lines but
	// stop at the first non-blank line so unrelated earlier text isn't matched.
	for j := index - 1; j >= 0 && j >= index-3; j-- {
		prevLine := strings.TrimSpace(allLines[j])
		if prevLine == "" {
			continue
		}
		if containsMonth(prevLine) {
			return true
		}
		break
	}

	// Fall back to checking subsequent lines for author-like patterns or dates,
	// for RFCs whose title precedes rather than follows the author/date block.
	if index+1 < len(allLines) {
		nextLine := strings.TrimSpace(allLines[index+1])
		// Empty line after title is common
		if nextLine == "" && index+2 < len(allLines) {
			nextLine = strings.TrimSpace(allLines[index+2])
		}
		// Look for author-like patterns or organization names
		if strings.Contains(nextLine, "@") || containsMonth(nextLine) {
			return true
		}
	}

	return false
}
