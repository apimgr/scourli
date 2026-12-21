package server

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/display"
	"github.com/apimgr/scourli/src/config"
)

type bannerWriteCounter struct {
	writes int
	bytes.Buffer
}

func (writer *bannerWriteCounter) Write(value []byte) (int, error) {
	writer.writes++
	return writer.Buffer.Write(value)
}

func (writer *bannerWriteCounter) WriteString(value string) (int, error) {
	writer.writes++
	return writer.Buffer.WriteString(value)
}

func TestBuildBannerInfoUsesResolvedFQDN(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.com")
	cfg := config.DefaultServerConfig()
	cfg.Server.Address = "0.0.0.0"
	cfg.Server.Port = 8080

	info := BuildBannerInfo(cfg, "")
	if info.HTTPAddr != "http://search.example.com:8080" {
		t.Fatalf("HTTPAddr = %q, want resolved FQDN URL", info.HTTPAddr)
	}
	if info.ListenAddr != "search.example.com:8080" {
		t.Fatalf("ListenAddr = %q, want resolved FQDN and port", info.ListenAddr)
	}
	if strings.Contains(info.ListenAddr, cfg.Server.Address) {
		t.Fatalf("ListenAddr leaked bind address %q", info.ListenAddr)
	}
	if info.Language != cfg.Server.I18n.DefaultLanguage {
		t.Fatalf("Language = %q, want configured default %q", info.Language, cfg.Server.I18n.DefaultLanguage)
	}
}

func TestBuildBannerInfoAllowsDevelopmentTLD(t *testing.T) {
	t.Setenv("DOMAIN", "search.localhost")
	cfg := config.DefaultServerConfig()
	cfg.Server.Address = "0.0.0.0"
	cfg.Server.Port = 8080
	cfg.Server.Mode = "development"

	info := BuildBannerInfo(cfg, "")
	if info.HTTPAddr != "http://search.localhost:8080" {
		t.Fatalf("HTTPAddr = %q, want configured development hostname", info.HTTPAddr)
	}
	if info.ListenAddr != "search.localhost:8080" {
		t.Fatalf("ListenAddr = %q, want resolved FQDN and port", info.ListenAddr)
	}
}

func TestBuildBannerInfoCapturesStartupTimeWithoutClaimingSMTPListener(t *testing.T) {
	t.Setenv("TZ", "America/New_York")
	cfg := config.DefaultServerConfig()
	cfg.Server.Notifications.Email.SMTP.Host = "smtp.example.test"
	cfg.Server.Notifications.Email.SMTP.Port = 2525

	info := BuildBannerInfo(cfg, "")
	if _, err := time.Parse("January 02, 2006 at 15:04:05 MST", info.StartupDatetime); err != nil {
		t.Fatalf("StartupDatetime = %q, want human-readable startup timestamp: %v", info.StartupDatetime, err)
	}
	if info.SMTPAddress != "" {
		t.Fatalf("SMTPAddress = %q, want empty because the server has no SMTP listener", info.SMTPAddress)
	}
}

func TestBannerLabelsUseLocalizedCatalogKeys(t *testing.T) {
	info := &BannerInfo{Language: "en", Mode: "debug"}
	if got := bannerText(info, "banner_listening_label"); got != "listening on" {
		t.Fatalf("localized listening label = %q", got)
	}
	if got := bannerText(info, "banner_admin_token_label"); got != "token" {
		t.Fatalf("localized one-time token label = %q", got)
	}
	if got := bannerModeText(info); got != "debug" {
		t.Fatalf("localized debug mode = %q, want debug", got)
	}
	icon, _ := bannerModeIcon(info.Mode)
	if icon != "🐛" {
		t.Fatalf("debug mode icon = %q, want 🐛", icon)
	}
}

func TestServerBannerUsesOneOrderedGroup(t *testing.T) {
	info := &BannerInfo{
		AppName: "scourli-cli", Version: "1.2.3", Language: "en", Mode: "production", Debug: true,
		RunUser: "search", RunGroup: "search", GlobalIPv4: "198.51.100.8", HTTPPort: 8080,
		TorAddr: "http://exampleonion.onion", I2PAddr: "http://example.b32.i2p",
		HTTPAddr: "http://search.example.test:8080", SetupToken: "adm_generated",
		StartupDatetime: "December 04, 2026 at 18:19:15 EST",
	}
	b := serverBanner(info)
	if len(b.Groups) != 1 || len(b.After) != 0 {
		t.Fatalf("server banner groups/after = %d/%d, want one group and no after lines", len(b.Groups), len(b.After))
	}
	lines := b.Groups[0]
	want := []string{
		"scourli-cli: 1.2.3",
		"mode: production [debugging]",
		"running as: search search",
		"listening on: 198.51.100.8:8080",
		"http://exampleonion.onion",
		"http://example.b32.i2p",
		"http://search.example.test:8080",
		"token: adm_generated (shown once)",
		"started on December 04, 2026 at 18:19:15 EST",
	}
	if len(lines) != len(want) {
		t.Fatalf("server banner lines = %d, want %d", len(lines), len(want))
	}
	for index, expected := range want {
		if lines[index].Plain != expected {
			t.Errorf("server banner line %d = %q, want %q", index+1, lines[index].Plain, expected)
		}
	}
	if !lines[7].NoWrap {
		t.Fatal("generated admin-token line must not wrap")
	}
}

func TestBannerDisclosesSetupTokenWithoutInteractiveTerminal(t *testing.T) {
	t.Setenv("TERM", "dumb")
	previous := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	t.Cleanup(func() { os.Stdout = previous })
	PrintBanner(&BannerInfo{AppName: "Scourli", Language: "en", Version: "1.0.0", Mode: "production", SetupToken: "adm_test-token"})
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = previous
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	outputText := string(output)
	if strings.Count(outputText, "token: adm_test-token (shown once)") != 1 {
		t.Fatalf("setup token disclosure count = %d, want 1: %s", strings.Count(outputText, "token: adm_test-token (shown once)"), outputText)
	}
	if strings.Index(outputText, "token: adm_test-token (shown once)") > strings.Index(outputText, "started on ") {
		t.Fatalf("setup token was not printed before the final timestamp: %s", outputText)
	}
}

func TestStartupBannerUsesOneWrite(t *testing.T) {
	t.Setenv("TERM", "dumb")
	writer := &bannerWriteCounter{}
	if err := writeBanner(writer, &BannerInfo{
		AppName: "Scourli", Language: "en", Version: "1.0.0", Mode: "production",
		SetupToken: "adm_example",
	}); err != nil {
		t.Fatalf("writeBanner() error = %v", err)
	}
	if writer.writes != 1 {
		t.Fatalf("startup banner writes = %d, want 1", writer.writes)
	}
	if !strings.Contains(writer.String(), "token: adm_example (shown once)") {
		t.Fatalf("one-time token disclosure missing from single startup write: %s", writer.String())
	}
}

func TestStartupBannerOmitsTokenWhenNotGenerated(t *testing.T) {
	writer := &bannerWriteCounter{}
	if err := writeBanner(writer, &BannerInfo{
		AppName: "Scourli", Language: "en", Version: "1.0.0", Mode: "production",
	}); err != nil {
		t.Fatalf("writeBanner() error = %v", err)
	}
	if strings.Contains(writer.String(), "token:") {
		t.Fatalf("startup banner disclosed a token without a generated token: %s", writer.String())
	}
}

func TestCompactBannerIncludesI2PAddress(t *testing.T) {
	previous := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	t.Cleanup(func() { os.Stdout = previous })
	printBannerCompact(&BannerInfo{
		AppName: "Scourli", Language: "en", Version: "1.0.0", Mode: "production",
		I2PAddr: "http://search.b32.i2p", ListenAddr: "search.example.com:8080",
		StartupDatetime: "November 28, 2026 at 12:00:00 EST", SMTPAddress: "smtp.example.test:2525",
	})
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = previous
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), "search.b32.i2p") {
		t.Fatalf("compact banner omitted I2P address: %s", output)
	}
	if !strings.Contains(string(output), "November 28, 2026 at 12:00:00 EST") {
		t.Fatalf("compact banner omitted captured startup timestamp: %s", output)
	}
	if !strings.Contains(string(output), "SMTP: smtp.example.test:2525") {
		t.Fatalf("compact banner omitted configured SMTP endpoint: %s", output)
	}
}

func TestPlainBannerPreservesOverlayAndSMTPLines(t *testing.T) {
	display.InitOutput("off")
	t.Cleanup(func() { display.InitOutput("auto") })
	previous := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	t.Cleanup(func() { os.Stdout = previous })
	printBannerPlain(&BannerInfo{
		AppName: "Scourli", Language: "en", Version: "1.0.0", Mode: "production",
		TorAddr: "http://search.onion", I2PAddr: "http://search.b32.i2p",
		SMTPAddress: "smtp.example.test:2525", StartupDatetime: "November 28, 2026 at 12:00:00 EST",
	})
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = previous
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	text := string(output)
	if !strings.Contains(text, "search.onion") || !strings.Contains(text, "search.b32.i2p") || !strings.Contains(text, "smtp.example.test") {
		t.Fatalf("plain banner dropped required lines: %s", text)
	}
	if strings.ContainsRune(text, '\033') {
		t.Fatalf("plain banner emitted ANSI escapes when colors are disabled: %q", text)
	}
	if !strings.Contains(text, "November 28, 2026 at 12:00:00 EST") {
		t.Fatalf("plain banner omitted its startup timestamp: %s", text)
	}
}

func TestFormatBannerTimestampUsesHumanReadableFormat(t *testing.T) {
	value := time.Date(2026, time.January, 5, 14, 3, 7, 0, time.UTC)
	if got, want := formatBannerTimestamp(value), "January 05, 2026 at 14:03:07 UTC"; got != want {
		t.Fatalf("formatBannerTimestamp() = %q, want %q", got, want)
	}
}

func TestBuildBannerInfoKeepsTorHTTPInHTTPSOnlyMode(t *testing.T) {
	t.Setenv("DOMAIN", "search.example.com")
	cfg := config.DefaultServerConfig()
	cfg.Server.Address = "0.0.0.0"
	cfg.Server.Port = 443
	cfg.Server.SSL.Enabled = true

	info := BuildBannerInfo(cfg, "https://exampleonion.onion")
	if info.TorAddr != "http://exampleonion.onion" {
		t.Fatalf("TorAddr = %q, want HTTP regardless of clearnet TLS mode", info.TorAddr)
	}
}
