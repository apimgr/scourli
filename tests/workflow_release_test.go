package tests

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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
				"Add distribution license to release notes",
				"Source code: MIT. Built binaries: %s. See LICENSE.md.",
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

func TestDistributionLicenseWorkflowYAMLParses(t *testing.T) {
	for _, provider := range []string{"github", "gitea", "forgejo"} {
		for _, workflow := range []string{"ci.yml", "docker.yml", "release.yml", "beta.yml"} {
			path := "../." + provider + "/workflows/" + workflow
			t.Run(path, func(t *testing.T) {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var document any
				if err := yaml.Unmarshal(data, &document); err != nil {
					t.Fatalf("%s is not valid YAML: %v", path, err)
				}
			})
		}
	}
	data, err := os.ReadFile("../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatalf(".gitlab-ci.yml is not valid YAML: %v", err)
	}
}

func TestCoverageMinimumResolver(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
		wantErr string
	}{
		{name: "default", content: "## Project variables\nproject_name: scourli\n", want: "60\n"},
		{name: "below floor", content: "## Project variables\ncoverage_minimum: 35\n", want: "60\n"},
		{name: "raises floor", content: "## Project variables\ncoverage_minimum: 75\n", want: "75\n"},
		{name: "ignores other sections", content: "## Project variables\nproject_name: scourli\n### Business logic\ncoverage_minimum: 90\n", want: "60\n"},
		{name: "rejects non-integer", content: "## Project variables\ncoverage_minimum: 75%\n", wantErr: "whole number"},
		{name: "rejects over 100", content: "## Project variables\ncoverage_minimum: 101\n", wantErr: "cannot exceed 100"},
		{name: "rejects duplicate", content: "## Project variables\ncoverage_minimum: 70\ncoverage_minimum: 80\n", wantErr: "defined more than once"},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			ideaPath := t.TempDir() + "/IDEA.md"
			if err := os.WriteFile(ideaPath, []byte(test.content), 0o600); err != nil {
				t.Fatal(err)
			}
			output, err := exec.Command("awk", "-f", "../scripts/coverage-minimum.awk", ideaPath).CombinedOutput()
			if test.wantErr != "" {
				if err == nil || !strings.Contains(string(output), test.wantErr) {
					t.Fatalf("resolver output = %q, error = %v; want error containing %q", output, err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolver failed: %v: %s", err, output)
			}
			if string(output) != test.want {
				t.Fatalf("resolver output = %q, want %q", output, test.want)
			}
		})
	}
}

func TestCoverageGatesUseIDEAMinimum(t *testing.T) {
	paths := []string{
		"../Makefile",
		"../.github/workflows/ci.yml",
		"../.gitea/workflows/ci.yml",
		"../.forgejo/workflows/ci.yml",
		"../.gitlab-ci.yml",
		"../Jenkinsfile",
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "coverage-minimum.awk IDEA.md") {
			t.Errorf("%s does not resolve the coverage floor from IDEA.md", path)
		}
	}
}

func TestDistributionLicenseMetadataUsesIDEAVariable(t *testing.T) {
	workflows := []string{
		"../.github/workflows/docker.yml",
		"../.gitea/workflows/docker.yml",
		"../.forgejo/workflows/docker.yml",
		"../.gitlab-ci.yml",
	}
	for _, path := range workflows {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		content := string(data)
		if path == "../.gitlab-ci.yml" {
			if !strings.Contains(content, "DISTRIBUTION_LICENSE=\"${DISTRIBUTION_LICENSE:-GPL-3.0-or-later}\"") {
				t.Errorf("%s does not apply the GPL-3.0-or-later default", path)
			}
			if !strings.Contains(content, "org.opencontainers.image.licenses=${DISTRIBUTION_LICENSE}") {
				t.Errorf("%s does not use the resolved distribution license", path)
			}
			if strings.Contains(content, "org.opencontainers.image.licenses=MIT") {
				t.Errorf("%s still labels built images as MIT", path)
			}
			continue
		}
		if !strings.Contains(content, "DISTRIBUTION_LICENSE=\"GPL-3.0-or-later\"") {
			t.Errorf("%s does not apply the GPL-3.0-or-later default", path)
		}
		if !strings.Contains(content, "org.opencontainers.image.licenses=${{ env.DISTRIBUTION_LICENSE }}") {
			t.Errorf("%s does not use the resolved distribution license", path)
		}
		if strings.Contains(content, "org.opencontainers.image.licenses=MIT") {
			t.Errorf("%s still labels built images as MIT", path)
		}
	}

	for path, required := range map[string][]string{
		"../Makefile": {
			"DISTRIBUTION_LICENSE := GPL-3.0-or-later",
			"--label \"org.opencontainers.image.licenses=$(DISTRIBUTION_LICENSE)\"",
			"--annotation \"manifest:org.opencontainers.image.licenses=$(DISTRIBUTION_LICENSE)\"",
		},
		"../Jenkinsfile": {
			"env.DISTRIBUTION_LICENSE = 'GPL-3.0-or-later'",
			"org.opencontainers.image.licenses=${DISTRIBUTION_LICENSE}",
		},
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		content := string(data)
		for _, needle := range required {
			if !strings.Contains(content, needle) {
				t.Errorf("%s is missing %q", path, needle)
			}
		}
	}
}

func TestGitLabReleaseDescriptionsUseResolvedDistributionLicense(t *testing.T) {
	data, err := os.ReadFile("../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	for _, required := range []string{
		"description: \"Source code: MIT. Built binaries: $DISTRIBUTION_LICENSE. See LICENSE.md.\"",
		"description: \"Devel build: ${CI_COMMIT_SHA:0:7}. Source code: MIT. Built binaries: $DISTRIBUTION_LICENSE. See LICENSE.md.\"",
		"dotenv: release.env",
	} {
		if !strings.Contains(content, required) {
			t.Errorf(".gitlab-ci.yml is missing %q", required)
		}
	}
}
