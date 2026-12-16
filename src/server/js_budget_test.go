package server

import (
	"os"
	"strings"
	"testing"
)

const (
	projectFeaturesMarker     = "// PROJECT_FEATURES_BEGIN"
	projectInitializersMarker = "// PROJECT_FEATURE_INITIALIZERS"
	projectFeatureMarker      = "// IDEA FEATURE: "
)

func TestJavaScriptBudgetsAndIDEASections(t *testing.T) {
	javascript, err := os.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}
	idea, err := os.ReadFile("../../IDEA.md")
	if err != nil {
		t.Fatalf("read IDEA.md: %v", err)
	}

	lines := strings.Split(string(javascript), "\n")
	featureStart := findJavaScriptMarker(lines, projectFeaturesMarker)
	initializersStart := findJavaScriptMarker(lines, projectInitializersMarker)
	if featureStart < 0 || initializersStart <= featureStart {
		t.Fatalf("app.js must delimit shared features, declared project features, and initializers")
	}

	totalLines := countJavaScriptCodeLines(lines)
	sharedLines := countJavaScriptCodeLines(lines[:featureStart])
	if totalLines > 1500 {
		t.Errorf("app.js has %d nonblank, noncomment lines; maximum is 1500", totalLines)
	}
	if sharedLines > 600 {
		t.Errorf("shared app.js features have %d nonblank, noncomment lines; maximum is 600", sharedLines)
	}
	t.Logf("app.js line budget: shared=%d/600 total=%d/1500", sharedLines, totalLines)

	declared := readIDEAJavaScriptFeatures(t, string(idea))
	sections := make(map[string]int)
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, projectFeatureMarker) {
			continue
		}
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, projectFeatureMarker))
		if name == "" {
			t.Errorf("app.js has an empty IDEA feature section at line %d", index+1)
			continue
		}
		if _, exists := sections[name]; exists {
			t.Errorf("app.js declares IDEA feature section %q more than once", name)
			continue
		}
		end := initializersStart
		for next := index + 1; next < initializersStart; next++ {
			if strings.HasPrefix(strings.TrimSpace(lines[next]), projectFeatureMarker) {
				end = next
				break
			}
		}
		sections[name] = countJavaScriptCodeLines(lines[index+1 : end])
	}

	for name := range declared {
		if count, exists := sections[name]; !exists {
			t.Errorf("IDEA.md JavaScript feature %q has no app.js section", name)
		} else if count == 0 {
			t.Errorf("app.js IDEA feature section %q has no code", name)
		}
	}
	for name := range sections {
		if !declared[name] {
			t.Errorf("app.js IDEA feature section %q is not declared in IDEA.md", name)
		}
	}
}

func findJavaScriptMarker(lines []string, marker string) int {
	for index, line := range lines {
		if strings.TrimSpace(line) == marker {
			return index
		}
	}
	return -1
}

func countJavaScriptCodeLines(lines []string) int {
	count := 0
	inBlockComment := false
	inTemplateString := false
	for _, line := range lines {
		lineHasCode := false
		var quote byte
		escaped := false
		for index := 0; index < len(line); {
			character := line[index]
			if inBlockComment {
				end := strings.Index(line[index:], "*/")
				if end < 0 {
					break
				}
				index += end + 2
				inBlockComment = false
				continue
			}
			if inTemplateString {
				if character > ' ' || character == '`' {
					lineHasCode = true
				}
				if escaped {
					escaped = false
					index++
					continue
				}
				switch character {
				case '\\':
					escaped = true
				case '`':
					inTemplateString = false
				}
				index++
				continue
			}
			if quote != 0 {
				lineHasCode = true
				if escaped {
					escaped = false
				} else if character == '\\' {
					escaped = true
				} else if character == quote {
					quote = 0
				}
				index++
				continue
			}
			if character == '/' && index+1 < len(line) {
				switch line[index+1] {
				case '/':
					index = len(line)
					continue
				case '*':
					inBlockComment = true
					index += 2
					continue
				}
			}
			if character == '\'' || character == '"' {
				quote = character
				lineHasCode = true
			} else if character == '`' {
				inTemplateString = true
				lineHasCode = true
			} else if character > ' ' {
				lineHasCode = true
			}
			index++
		}
		if lineHasCode {
			count++
		}
	}
	return count
}

func TestCountJavaScriptCodeLinesPreservesCodeAroundComments(t *testing.T) {
	lines := []string{
		"/" + "* comment */ run();",
		"  * 2;",
		`const url = "https:` + "/" + `/example.test"; ` + "/" + `/ trailing comment`,
		"/" + "/ comment only",
		"/" + "* block comment begins",
		" * block comment content",
		" */ const value = 1;",
	}
	if got, want := countJavaScriptCodeLines(lines), 4; got != want {
		t.Fatalf("countJavaScriptCodeLines() = %d, want %d", got, want)
	}
}

func readIDEAJavaScriptFeatures(t *testing.T, content string) map[string]bool {
	t.Helper()
	lines := strings.Split(content, "\n")
	start := -1
	for index, line := range lines {
		if strings.TrimSpace(line) == "### JavaScript features" {
			start = index + 1
			break
		}
	}
	if start < 0 {
		t.Fatal("IDEA.md is missing ### JavaScript features")
	}

	features := make(map[string]bool)
	for _, line := range lines[start:] {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#### ") {
			break
		}
		if !strings.HasPrefix(trimmed, "|") || strings.HasPrefix(trimmed, "| Feature") || strings.HasPrefix(trimmed, "|---") {
			continue
		}
		columns := strings.Split(trimmed, "|")
		if len(columns) < 3 {
			continue
		}
		name := strings.TrimSpace(columns[1])
		if name != "" {
			features[name] = true
		}
	}
	if len(features) == 0 {
		t.Fatal("IDEA.md JavaScript feature inventory is empty")
	}
	return features
}
