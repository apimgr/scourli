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
	featureFiles := make(map[string]bool)
	for name, file := range declared {
		if name == "" || file == "" {
			t.Errorf("IDEA.md contains an empty JavaScript feature or file")
			continue
		}
		featureFiles[file] = true
		if !strings.HasPrefix(file, "static/js/pages/") && !strings.HasPrefix(file, "static/js/components/") && file != "app.js" {
			t.Errorf("IDEA.md JavaScript feature %q has unsupported file %q", name, file)
			continue
		}
		path := file
		if file == "app.js" {
			path = "static/js/app.js"
		}
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Errorf("IDEA.md JavaScript feature %q references missing %s: %v", name, file, readErr)
			continue
		}
		if !strings.Contains(string(content), projectFeatureMarker+name) {
			t.Errorf("IDEA.md JavaScript feature %q has no marker in %s", name, file)
		}
		if file != "app.js" && countJavaScriptCodeLines(strings.Split(string(content), "\n")) > 300 {
			t.Errorf("%s exceeds the 300 nonblank, noncomment line budget", file)
		}
	}

	for _, directory := range []string{"static/js/pages", "static/js/components"} {
		entries, readErr := os.ReadDir(directory)
		if readErr != nil {
			t.Fatalf("read scoped JavaScript directory %s: %v", directory, readErr)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".js") {
				continue
			}
			file := directory + "/" + entry.Name()
			if !featureFiles[file] {
				t.Errorf("scoped JavaScript file %s has no IDEA.md row", file)
			}
		}
	}

	for name, file := range declared {
		if file == "app.js" {
			continue
		}
		assetPath := "/" + file
		matched := false
		for _, template := range []string{"template/page/index.tmpl", "template/page/search.tmpl", "template/page/direct.tmpl", "template/page/preferences_tools.tmpl"} {
			content, readErr := os.ReadFile(template)
			if readErr != nil {
				t.Fatalf("read page template %s: %v", template, readErr)
			}
			if strings.Contains(string(content), assetPath) {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("IDEA.md JavaScript feature %q file %s is not requested by a page template", name, file)
		}
	}

	appFeatures := make(map[string]bool)
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, projectFeatureMarker) {
			name := strings.TrimSpace(strings.TrimPrefix(trimmed, projectFeatureMarker))
			appFeatures[name] = true
			if declared[name] != "app.js" {
				t.Errorf("app.js feature %q is not declared for app.js in IDEA.md", name)
			}
			if countJavaScriptCodeLines(lines[index+1:initializersStart]) == 0 {
				t.Errorf("app.js IDEA feature section %q has no code", name)
			}
		}
	}
	for name, file := range declared {
		if file == "app.js" && !appFeatures[name] {
			t.Errorf("IDEA.md JavaScript feature %q has no app.js section", name)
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

func readIDEAJavaScriptFeatures(t *testing.T, content string) map[string]string {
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

	features := make(map[string]string)
	for _, line := range lines[start:] {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#### ") {
			break
		}
		if !strings.HasPrefix(trimmed, "|") || strings.HasPrefix(trimmed, "| Feature") || strings.HasPrefix(trimmed, "|---") {
			continue
		}
		columns := strings.Split(trimmed, "|")
		if len(columns) < 6 {
			continue
		}
		name := strings.TrimSpace(columns[1])
		file := strings.TrimSpace(columns[2])
		if name != "" {
			features[name] = strings.Trim(file, "`")
		}
	}
	if len(features) == 0 {
		t.Fatal("IDEA.md JavaScript feature inventory is empty")
	}
	return features
}
