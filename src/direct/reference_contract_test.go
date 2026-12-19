package direct

import (
	"context"
	"strings"
	"testing"
)

func TestMIMEAnswerIncludesIDEAReferenceFields(t *testing.T) {
	answer, err := NewMIMEHandler().HandleDirectQuery(context.Background(), "pdf")
	if err != nil {
		t.Fatal(err)
	}
	if answer == nil {
		t.Fatal("MIME lookup returned nil answer")
	}
	for _, key := range []string{"compressible", "iana_registration_status", "common_software", "related_types"} {
		if _, ok := answer.Data[key]; !ok {
			t.Errorf("MIME answer missing %q", key)
		}
	}
	if compressible, ok := answer.Data["compressible"].(bool); !ok || compressible {
		t.Errorf("PDF compressible = %v, want false", answer.Data["compressible"])
	}
	if registrationStatus, ok := answer.Data["iana_registration_status"].(string); !ok || registrationStatus != "unknown" {
		t.Errorf("PDF IANA registration status = %v, want unknown without a bundled registry", answer.Data["iana_registration_status"])
	}
	for _, field := range []string{"Compressible", "IANA registration", "Common software", "Related MIME types"} {
		if !strings.Contains(answer.Content, field) {
			t.Errorf("MIME HTML missing %q field", field)
		}
	}
}

func TestLicenseAnswersIncludeUseCaseForEverySupportedRecord(t *testing.T) {
	for alias, info := range licenseDB {
		t.Run(alias, func(t *testing.T) {
			answer, err := NewLicenseHandler().HandleDirectQuery(context.Background(), info.SPDX)
			if err != nil {
				t.Fatal(err)
			}
			if answer == nil {
				t.Fatal("license lookup returned nil answer")
			}
			useCase, ok := answer.Data["use_cases"].(string)
			if !ok || useCase == "" {
				t.Fatalf("license use_cases = %#v, want nonempty string", answer.Data["use_cases"])
			}
			licenseText, ok := answer.Data["license_text"].(string)
			if !ok || licenseText == "" {
				t.Fatalf("license_text = %#v, want nonempty text", answer.Data["license_text"])
			}
			if !strings.Contains(answer.Content, "Use cases") {
				t.Error("license HTML missing use cases section")
			}
			if _, ok := answer.Data["compatibility_guidance"].(string); !ok || answer.Data["compatibility_guidance"] == "" {
				t.Error("license answer missing case-by-case compatibility guidance")
			}
			if !strings.Contains(answer.Content, "Compatibility with other licenses") {
				t.Error("license HTML missing compatibility guidance section")
			}
		})
	}
}

func TestLicenseUseCaseRendersWithoutFullLicenseText(t *testing.T) {
	info := struct {
		SPDX        string
		Name        string
		Permissions []string
		Conditions  []string
		Limitations []string
		OSI         bool
		Copyleft    bool
	}{SPDX: "TEST", Name: "Test License"}

	content := formatLicenseContent(info, "", "Test use case")
	if !strings.Contains(content, "Test use case") {
		t.Fatal("license use case was hidden because full text was unavailable")
	}
}
