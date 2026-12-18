package tests

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestJenkinsCredentialsAreScopedToTrustedPublishingStages(t *testing.T) {
	data, err := os.ReadFile("../Jenkinsfile")
	if err != nil {
		t.Fatal(err)
	}
	jenkinsfile := string(data)

	environmentStart := strings.Index(jenkinsfile, "    environment {")
	stagesStart := strings.Index(jenkinsfile, "    stages {")
	if environmentStart < 0 || stagesStart <= environmentStart {
		t.Fatal("Jenkins pipeline environment or stages block is missing")
	}
	if strings.Contains(jenkinsfile[environmentStart:stagesStart], "credentials(") {
		t.Fatal("credential secrets must not be bound in the pipeline-wide environment")
	}

	dockerStage := stageBody(t, jenkinsfile, "Docker", "Docker: Devel")
	if !strings.Contains(dockerStage, "branch 'main'") || !strings.Contains(dockerStage, "buildingTag()") {
		t.Fatal("Docker publishing must run only for main or a tag build")
	}
	if !strings.Contains(dockerStage, "withCredentials(") {
		t.Fatal("Docker publishing must bind its credential only inside the trusted stage")
	}

	develStage := stageBody(t, jenkinsfile, "Docker: Devel", "")
	if !strings.Contains(develStage, "branch 'main'") || !strings.Contains(develStage, "withCredentials(") {
		t.Fatal("devel image publishing must bind its credential only on main")
	}
}

func TestJenkinsAcceptsOnlySupportedReleaseTags(t *testing.T) {
	data, err := os.ReadFile("../Jenkinsfile")
	if err != nil {
		t.Fatal(err)
	}
	setup := stageBody(t, string(data), "Setup", "Generate API artifacts")
	for _, required := range []string{
		`env.TAG_NAME ==~ /^(\d{14}|[vV]?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*))-beta$/`,
		`env.TAG_NAME ==~ /^[vV]?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/`,
		`error("Unsupported release tag '${env.TAG_NAME}'")`,
	} {
		if !strings.Contains(setup, required) {
			t.Errorf("Jenkins Setup does not enforce supported release tags with %q", required)
		}
	}
}

func stageBody(t *testing.T, source, name, nextName string) string {
	t.Helper()
	marker := "stage('" + name + "')"
	start := strings.Index(source, marker)
	if start < 0 {
		t.Fatalf("Jenkins stage %q is missing", name)
	}
	end := len(source)
	if nextName != "" {
		next := strings.Index(source[start+len(marker):], "stage('"+nextName+"')")
		if next < 0 {
			t.Fatalf("Jenkins stage %q is missing", nextName)
		}
		end = start + len(marker) + next
	}
	body := source[start:end]
	if !regexp.MustCompile(`(?m)^\s*stage\('`).MatchString(body) {
		t.Fatalf("could not identify body for Jenkins stage %q", name)
	}
	return body
}
