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
	for _, key := range []string{"compressible", "iana_registration_status", "common_software", "related_types", "source"} {
		if _, ok := answer.Data[key]; !ok {
			t.Errorf("MIME answer missing %q", key)
		}
	}
	if compressible, ok := answer.Data["compressible"].(bool); !ok || compressible {
		t.Errorf("PDF compressible = %v, want false", answer.Data["compressible"])
	}
	if registrationStatus, ok := answer.Data["iana_registration_status"].(string); !ok || registrationStatus != "registered" {
		t.Errorf("PDF IANA registration status = %v, want registered", answer.Data["iana_registration_status"])
	}
	if answer.Source != "mime-db v1.54.0" || answer.SourceURL != "https://github.com/jshttp/mime-db/tree/v1.54.0" {
		t.Errorf("MIME source = %q (%q), want pinned mime-db v1.54.0", answer.Source, answer.SourceURL)
	}
	for _, field := range []string{"Compressible", "IANA registration", "Common software", "Related MIME types"} {
		if !strings.Contains(answer.Content, field) {
			t.Errorf("MIME HTML missing %q field", field)
		}
	}
}

func TestMIMEHandlerUsesBundledRegistry(t *testing.T) {
	if len(mimeDB) < 2500 {
		t.Fatalf("bundled MIME record count = %d, want at least 2500", len(mimeDB))
	}
	answer, err := NewMIMEHandler().HandleDirectQuery(context.Background(), "wasm")
	if err != nil {
		t.Fatal(err)
	}
	if answer.Title != "application/wasm" {
		t.Fatalf("WASM lookup title = %q, want application/wasm", answer.Title)
	}
	if answer.Data["iana_registration_status"] != "registered" || answer.Data["source"] != "iana" {
		t.Errorf("WASM registry metadata = status %v, source %v; want registered/iana", answer.Data["iana_registration_status"], answer.Data["source"])
	}
	if got := extToMIME[".wasm"]; got != "application/wasm" {
		t.Errorf(".wasm lookup = %q, want application/wasm", got)
	}
	structured, err := NewMIMEHandler().HandleDirectQuery(context.Background(), "application/ld+json")
	if err != nil {
		t.Fatal(err)
	}
	if structured.Data["binary"] != false || structured.Data["compressible"] != true {
		t.Errorf("structured JSON flags = binary %v, compressible %v; want false/true", structured.Data["binary"], structured.Data["compressible"])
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
			licenseTemplate, ok := answer.Data["license_template"].(string)
			if !ok || licenseTemplate == "" {
				t.Fatalf("license_template = %#v, want nonempty text", answer.Data["license_template"])
			}
			for _, placeholder := range []string{"<year>", "<copyright holders>", "<owner>", "<name of author>", "<program>"} {
				if strings.Contains(licenseTemplate, placeholder) {
					t.Errorf("license template retains placeholder %q", placeholder)
				}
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

	content := formatLicenseContent(info, "", "", "Test use case")
	if !strings.Contains(content, "Test use case") {
		t.Fatal("license use case was hidden because full text was unavailable")
	}
}
