package instant

import (
	"context"
	"fmt"
	"html"
	"regexp"
	"strings"

	"github.com/apimgr/scourli/src/common/i18n"
)

var diffPattern = regexp.MustCompile(`(?s)^diff:(.*)\|\|\|(.*)$`)

// DiffHandler creates a local, escaped comparison for the IDEA diff answer.
type DiffHandler struct{}

// NewDiffHandler creates the local text comparison handler.
func NewDiffHandler() *DiffHandler { return &DiffHandler{} }

func (h *DiffHandler) Name() string { return "diff" }

func (h *DiffHandler) Patterns() []*regexp.Regexp { return []*regexp.Regexp{diffPattern} }

func (h *DiffHandler) CanHandle(query string) bool { return diffPattern.MatchString(query) }

func (h *DiffHandler) HandleInstantQuery(ctx context.Context, query string) (*Answer, error) {
	matches := diffPattern.FindStringSubmatch(query)
	if matches == nil {
		return nil, nil
	}
	oldLines := strings.Split(matches[1], "\n")
	newLines := strings.Split(matches[2], "\n")
	rows, added, removed := compareLines(oldLines, newLines)

	var content strings.Builder
	content.WriteString(`<table class="instant-diff"><thead><tr><th scope="col">Old</th><th scope="col">New</th></tr></thead><tbody>`)
	for _, row := range rows {
		content.WriteString("<tr><td>")
		if row.oldLine != nil {
			fmt.Fprintf(&content, `<del><span class="instant-diff-line-number">%d</span> %s</del>`, row.oldNumber, html.EscapeString(*row.oldLine))
		}
		content.WriteString("</td><td>")
		if row.newLine != nil {
			fmt.Fprintf(&content, `<ins><span class="instant-diff-line-number">%d</span> %s</ins>`, row.newNumber, html.EscapeString(*row.newLine))
		}
		content.WriteString("</td></tr>")
	}
	content.WriteString("</tbody></table>")
	fmt.Fprintf(&content, `<p class="instant-diff-summary">Added: %d; removed: %d; unchanged: %d</p>`, added, removed, len(rows)-added-removed)
	return &Answer{
		Type:    "diff",
		Query:   query,
		Title:   i18n.T(LangFromContext(ctx), "direct.text_diff_title"),
		Content: content.String(),
		Data: map[string]interface{}{
			"added":     added,
			"removed":   removed,
			"unchanged": len(rows) - added - removed,
		},
	}, nil
}

type diffRow struct {
	oldLine, newLine     *string
	oldNumber, newNumber int
}

func compareLines(oldLines, newLines []string) ([]diffRow, int, int) {
	rows := make([]diffRow, 0, len(oldLines)+len(newLines))
	common := longestCommonLines(oldLines, newLines)
	oldIndex, newIndex, oldNumber, newNumber := 0, 0, 1, 1
	added, removed := 0, 0
	for _, line := range common {
		for oldIndex < line.oldIndex {
			value := oldLines[oldIndex]
			rows = append(rows, diffRow{oldLine: &value, oldNumber: oldNumber})
			oldIndex++
			oldNumber++
			removed++
		}
		for newIndex < line.newIndex {
			value := newLines[newIndex]
			rows = append(rows, diffRow{newLine: &value, newNumber: newNumber})
			newIndex++
			newNumber++
			added++
		}
		oldValue, newValue := oldLines[oldIndex], newLines[newIndex]
		rows = append(rows, diffRow{oldLine: &oldValue, newLine: &newValue, oldNumber: oldNumber, newNumber: newNumber})
		oldIndex++
		newIndex++
		oldNumber++
		newNumber++
	}
	for oldIndex < len(oldLines) {
		value := oldLines[oldIndex]
		rows = append(rows, diffRow{oldLine: &value, oldNumber: oldNumber})
		oldIndex++
		oldNumber++
		removed++
	}
	for newIndex < len(newLines) {
		value := newLines[newIndex]
		rows = append(rows, diffRow{newLine: &value, newNumber: newNumber})
		newIndex++
		newNumber++
		added++
	}
	return rows, added, removed
}

type commonLine struct{ oldIndex, newIndex int }

func longestCommonLines(oldLines, newLines []string) []commonLine {
	lengths := make([][]int, len(oldLines)+1)
	for oldIndex := range lengths {
		lengths[oldIndex] = make([]int, len(newLines)+1)
	}
	for oldIndex := len(oldLines) - 1; oldIndex >= 0; oldIndex-- {
		for newIndex := len(newLines) - 1; newIndex >= 0; newIndex-- {
			if oldLines[oldIndex] == newLines[newIndex] {
				lengths[oldIndex][newIndex] = lengths[oldIndex+1][newIndex+1] + 1
			} else if lengths[oldIndex+1][newIndex] >= lengths[oldIndex][newIndex+1] {
				lengths[oldIndex][newIndex] = lengths[oldIndex+1][newIndex]
			} else {
				lengths[oldIndex][newIndex] = lengths[oldIndex][newIndex+1]
			}
		}
	}
	common := make([]commonLine, 0, lengths[0][0])
	for oldIndex, newIndex := 0, 0; oldIndex < len(oldLines) && newIndex < len(newLines); {
		if oldLines[oldIndex] == newLines[newIndex] {
			common = append(common, commonLine{oldIndex: oldIndex, newIndex: newIndex})
			oldIndex++
			newIndex++
		} else if lengths[oldIndex+1][newIndex] >= lengths[oldIndex][newIndex+1] {
			oldIndex++
		} else {
			newIndex++
		}
	}
	return common
}
