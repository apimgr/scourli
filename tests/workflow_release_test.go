package tests

import (
	"os"
	"strings"
	"testing"
)

func TestReleaseWorkflowNotesIncludeChangeSetAndBreakingCallout(t *testing.T) {
	workflows := []struct {
		path   string
		github bool
	}{
		{path: "../.github/workflows/release.yml", github: true},
		{path: "../.github/workflows/beta.yml", github: true},
		{path: "../.gitea/workflows/release.yml"},
		{path: "../.gitea/workflows/beta.yml"},
		{path: "../.forgejo/workflows/release.yml"},
		{path: "../.forgejo/workflows/beta.yml"},
	}

	for _, workflow := range workflows {
		workflow := workflow
		t.Run(workflow.path, func(t *testing.T) {
			data, err := os.ReadFile(workflow.path)
			if err != nil {
				t.Fatal(err)
			}
			content := string(data)
			for _, required := range []string{
				"body_path: release-notes.md",
				"Guard generated text",
				"## Breaking changes",
			} {
				if !strings.Contains(content, required) {
					t.Errorf("%s is missing %q", workflow.path, required)
				}
			}
			if workflow.github {
				if !strings.Contains(content, "generate_release_notes: true") {
					t.Error("GitHub must append its generated change set to the breaking-changes callout")
				}
				return
			}
			for _, required := range []string{
				"Generate release notes",
				"## Changes",
			} {
				if !strings.Contains(content, required) {
					t.Errorf("%s is missing %q", workflow.path, required)
				}
			}
			if strings.Contains(content, "generate_release_notes: true") {
				t.Error("Gitea and Forgejo must use the explicit change list when supplying a body file")
			}
		})
	}
}
