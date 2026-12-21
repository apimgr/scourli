package instant

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/direct"
)

var ideaDirectPrefixHeading = regexp.MustCompile(`^##### ([a-z0-9_-]+):`)

func TestIDEADirectAnswerPrefixesAreImplementedOrTracked(t *testing.T) {
	idea, err := os.ReadFile("../../IDEA.md")
	if err != nil {
		t.Fatalf("read IDEA.md direct-answer inventory: %v", err)
	}
	text := string(idea)
	start := strings.Index(text, "#### Direct Answers (Full Page Results)")
	if start < 0 {
		t.Fatal("IDEA.md direct-answer inventory heading not found")
	}
	section := text[start:]
	if end := strings.Index(section, "#### Direct Answer Behavior"); end >= 0 {
		section = section[:end]
	}
	manager := direct.NewManager()
	for _, line := range strings.Split(section, "\n") {
		match := ideaDirectPrefixHeading.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		prefix := match[1]
		answerType, _ := manager.Parse(prefix + ":placeholder")
		if answerType == "" {
			t.Errorf("IDEA direct-answer prefix %q is not recognized by the full-page direct-answer manager", prefix)
			continue
		}
		if _, ok := manager.GetHandler(answerType); !ok {
			t.Errorf("IDEA direct-answer prefix %q resolves to unregistered handler type %q", prefix, answerType)
		}
	}
}
