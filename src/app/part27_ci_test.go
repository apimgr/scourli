package app

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCIUsesCanonicalGoCachesAndSnapshotGeneration(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller did not return the test source path")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "../.."))
	for _, name := range []string{".gitignore", ".dockerignore"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), ".ci-tmp/") {
			t.Errorf("%s does not ignore the forbidden legacy CI temp directory", name)
		}
	}
	workflowFiles := []string{
		".github/workflows/ci.yml", ".github/workflows/beta.yml",
		".github/workflows/devel.yml", ".github/workflows/release.yml",
		".gitea/workflows/ci.yml", ".gitea/workflows/beta.yml",
		".gitea/workflows/devel.yml", ".gitea/workflows/release.yml",
		".forgejo/workflows/ci.yml", ".forgejo/workflows/beta.yml",
		".forgejo/workflows/devel.yml", ".forgejo/workflows/release.yml",
	}
	for _, name := range workflowFiles {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(root, name))
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			for _, want := range []string{
				"GOMODCACHE: /usr/local/share/go/pkg/mod", "GOCACHE: /usr/local/share/go/cache",
				"PROJECT_TMP_DIR: /root/.local/tmp/apimgr/scourli",
				"TMPDIR: /root/.local/tmp", "bash scripts/check-generated.sh",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("workflow is missing %q", want)
				}
			}
			for _, forbidden := range []string{
				"go run ./src/apigen", "go generate ./src/swagger/...", "TMPDIR:-/tmp",
				"/root/.local/tmp/apimgr/scourli/go/mod", "/root/.local/tmp/apimgr/scourli/go/build",
				`GOMODCACHE="$PROJECT_TMP_DIR/go/mod"`, `GOCACHE="$PROJECT_TMP_DIR/go/build"`,
			} {
				if strings.Contains(text, forbidden) {
					t.Errorf("workflow still contains in-place generation or a forbidden temp fallback %q", forbidden)
				}
			}
		})
	}

	for _, name := range []string{".gitlab-ci.yml", "Jenkinsfile"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(root, name))
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			for _, want := range []string{"GOMODCACHE", "GOCACHE", "scripts/check-generated.sh"} {
				if !strings.Contains(text, want) {
					t.Errorf("provider config is missing %q", want)
				}
			}
			if name == ".gitlab-ci.yml" {
				for _, want := range []string{
					`TMPDIR: "/root/.local/tmp"`,
					`PROJECT_TMP_DIR: "/root/.local/tmp/apimgr/scourli"`,
					`GOMODCACHE: "/usr/local/share/go/pkg/mod"`,
					`GOCACHE: "/usr/local/share/go/cache"`,
				} {
					if !strings.Contains(text, want) {
						t.Errorf("GitLab configuration is missing %q", want)
					}
				}
			}
			for _, forbidden := range []string{"go run ./src/apigen", "go generate ./src/swagger/...", "TMPDIR:-/tmp", "/tmp/${PROJECT_ORG}"} {
				if strings.Contains(text, forbidden) {
					t.Errorf("provider config still contains in-place generation or a forbidden temp fallback %q", forbidden)
				}
			}
			if name == "Jenkinsfile" {
				goRuns := strings.Count(text, "casjaysdev/go:latest")
				for _, variable := range []string{"-e GOMODCACHE=/usr/local/share/go/pkg/mod", "-e GOCACHE=/usr/local/share/go/cache"} {
					if count := strings.Count(text, variable); count != goRuns {
						t.Errorf("Jenkins Go container count = %d, want %d cache assignments for %q", goRuns, count, variable)
					}
				}
				if strings.Contains(text, "${JENKINS_HOME}/cache/") {
					t.Error("Jenkins still uses a provider-specific cache path")
				}
			}
			if name == ".gitlab-ci.yml" && !strings.Contains(text, `rm -r -- "$PROJECT_TMP_DIR"`) {
				t.Error("GitLab does not remove its external project temporary tree after jobs")
			}
			if name == ".gitlab-ci.yml" && strings.Contains(text, ".ci-tmp") {
				t.Error("GitLab creates a forbidden workspace-local temporary directory")
			}
			if name == ".gitlab-ci.yml" && (strings.HasPrefix(text, "cache:") || strings.Contains(text, "\ncache:")) {
				t.Error("GitLab configures a forbidden workspace-relative cache")
			}
		})
	}
}

func TestGeneratedSnapshotCheckerUsesDisposableRunCopy(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller did not return the test source path")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "../.."))
	data, err := os.ReadFile(filepath.Join(root, "scripts/check-generated.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"$PROJECT_TMP_DIR/runs", "PROJECT_ORG=$(sed -n", "INTERNAL_NAME=$(sed -n",
		"cp -R -- \"$PROJECT_ROOT/src\" \"$candidate/src\"",
		"cp -R -- \"$PROJECT_ROOT/tests\" \"$candidate/tests\"",
		"go mod tidy", "go mod download",
		"diff -u \"$PROJECT_ROOT/go.mod\" \"$candidate/go.mod\"",
		"diff -u \"$PROJECT_ROOT/go.sum\" \"$candidate/go.sum\"",
		"cd \"$candidate\"", "diff -u \"$PROJECT_ROOT/src/graphql/schema_generated.go\"",
		"diff -u \"$PROJECT_ROOT/src/swagger/openapi.json\"", "if [ \"$update\" = --update ]",
		"cp -- \"$candidate/go.mod\" \"$PROJECT_ROOT/go.mod\"",
		"cp -- \"$candidate/go.sum\" \"$PROJECT_ROOT/go.sum\"",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("snapshot checker is missing %q", want)
		}
	}
}

func TestImageCheckUsesCanonicalTempFallback(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller did not return the test source path")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "../.."))
	data, err := os.ReadFile(filepath.Join(root, "tests/docker-image-check.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, `TMP_ROOT="${TMPDIR:-$HOME/.local/tmp}"`) {
		t.Fatal("image checker does not use the canonical temp fallback")
	}
	if strings.Contains(text, "TMPDIR:-/tmp") {
		t.Fatal("image checker still falls back to /tmp")
	}
}
