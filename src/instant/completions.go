package instant

import "strings"

var answerCompletionQueries = []string{
	"#2 + 2",
	"#5 miles in km",
	"#100 usd to eur",
	"#weather in tokyo",
	"#define ubiquitous",
	"#synonyms for happy",
	"#what is my ip",
	"#zip 10001",
	"#color red",
	"#time in tokyo",
	"#days until christmas",
	"#sha256 hello",
	"#base64 encode hello",
	"#url encode hello world",
	"#generate uuid",
	"#generate password",
	"#qr https://example.com",
	"#timer 5 minutes",
	"#random number",
	"#lorem ipsum",
	"#bitcoin price",
	"#stock AAPL",
	"#track 1Z999AA10123456784",
	"#translate hello to Spanish",
	"#wiki moon",
	"#Premier League scores",
	"#calories in banana",
}

// NormalizeCompletionPrefix removes the optional instant-answer completion marker.
func NormalizeCompletionPrefix(query string) string {
	query = strings.TrimSpace(query)
	if strings.HasPrefix(query, "#") {
		query = strings.TrimSpace(strings.TrimPrefix(query, "#"))
	}
	return query
}

// CompletionSuggestions returns the server-owned instant-answer examples
// matching an optional # completion prefix.
func (m *Manager) CompletionSuggestions(query string) []string {
	if m == nil {
		return nil
	}
	query = strings.TrimSpace(query)
	if !strings.HasPrefix(query, "#") {
		return nil
	}
	prefix := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(query, "#")))
	suggestions := make([]string, 0, len(answerCompletionQueries))
	for _, suggestion := range answerCompletionQueries {
		value := strings.TrimPrefix(suggestion, "#")
		if strings.HasPrefix(strings.ToLower(value), prefix) {
			suggestions = append(suggestions, suggestion)
		}
	}
	return suggestions
}
