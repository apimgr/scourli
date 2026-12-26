package email

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestCustomTemplateRejectsVariableFromAnotherTemplate(t *testing.T) {
	parent := filepath.Join(os.TempDir(), config.ProjectOrg)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatalf("create project temp parent: %v", err)
	}
	configDir, err := os.MkdirTemp(parent, config.InternalName+"-")
	if err != nil {
		t.Fatalf("create project temp directory: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(configDir); err != nil {
			t.Errorf("remove project temp directory: %v", err)
		}
	})
	config.SetConfigDirOverride(configDir)
	t.Cleanup(func() { config.SetConfigDirOverride("") })

	templateDir := filepath.Join(configDir, "template", "email")
	if err := os.MkdirAll(templateDir, 0o700); err != nil {
		t.Fatalf("create template directory: %v", err)
	}
	templatePath := filepath.Join(templateDir, string(TemplateSecurityAlert)+".txt")
	if err := os.WriteFile(templatePath, []byte("Subject: Alert\n---\nTask: {task_name}\n"), 0o600); err != nil {
		t.Fatalf("write template override: %v", err)
	}

	_, validationErrors, _ := NewEmailTemplate().ValidateTemplates("Scourli", "https://scourli.example.test")
	for _, validationErr := range validationErrors {
		if strings.Contains(validationErr.Error(), "security_alert: Unknown variable: {task_name}") {
			return
		}
	}
	t.Fatalf("validation errors = %v, want security_alert to reject scheduler_error's task_name variable", validationErrors)
}
