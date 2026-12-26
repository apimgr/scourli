package email

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func TestBuildRawMessageUsesRFC5322AndAlternativeMIME(t *testing.T) {
	const (
		fromName = "Équipe Scourli"
		to       = "recipient@example.test"
		subject  = "Résumé du service"
		plain    = "Service status is healthy."
		htmlBody = "<p>Service status is healthy.</p>"
	)
	mailer := NewMailer(&EmailConfig{
		FQDN: "scourli.example.test",
		From: FromConfig{Name: fromName, Email: "no-reply@example.test"},
	})
	message := NewMessage([]string{to}, subject, plain)
	message.SetHTML(htmlBody)

	raw, err := mailer.buildRawMessage(message, to)
	if err != nil {
		t.Fatalf("buildRawMessage() error = %v", err)
	}
	if strings.Contains(strings.ReplaceAll(string(raw), "\r\n", ""), "\n") {
		t.Fatal("message contains a bare LF instead of CRLF")
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("parse message: %v", err)
	}
	from, err := mail.ParseAddress(parsed.Header.Get("From"))
	if err != nil {
		t.Fatalf("parse From header: %v", err)
	}
	if from.Name != fromName || from.Address != "no-reply@example.test" {
		t.Fatalf("From = %#v, want decoded name %q and configured address", from, fromName)
	}
	if got := parsed.Header.Get("To"); got != to {
		t.Fatalf("To = %q, want %q", got, to)
	}
	if got := parsed.Header.Get("Bcc"); got != "" {
		t.Fatalf("message has forbidden Bcc header %q", got)
	}
	decoder := new(mime.WordDecoder)
	decodedSubject, err := decoder.DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil {
		t.Fatalf("decode Subject header: %v", err)
	}
	if decodedSubject != subject {
		t.Fatalf("decoded Subject = %q, want %q", decodedSubject, subject)
	}
	if got := parsed.Header.Get("MIME-Version"); got != "1.0" {
		t.Fatalf("MIME-Version = %q, want 1.0", got)
	}
	if got := parsed.Header.Get("Auto-Submitted"); got != "auto-generated" {
		t.Fatalf("Auto-Submitted = %q, want auto-generated", got)
	}
	if _, err := mail.ParseDate(parsed.Header.Get("Date")); err != nil {
		t.Fatalf("invalid Date header: %v", err)
	}
	messageID := parsed.Header.Get("Message-ID")
	if !strings.HasPrefix(messageID, "<") || !strings.HasSuffix(messageID, "@scourli.example.test>") {
		t.Fatalf("Message-ID = %q, want configured FQDN", messageID)
	}
	secondRaw, err := mailer.buildRawMessage(message, to)
	if err != nil {
		t.Fatalf("build second message: %v", err)
	}
	secondParsed, err := mail.ReadMessage(bytes.NewReader(secondRaw))
	if err != nil {
		t.Fatalf("parse second message: %v", err)
	}
	if secondParsed.Header.Get("Message-ID") == messageID {
		t.Fatal("consecutive messages reused Message-ID")
	}
	mediaType, parameters, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/alternative" {
		t.Fatalf("Content-Type = %q, %v; want multipart/alternative", mediaType, err)
	}
	multipartReader := multipart.NewReader(parsed.Body, parameters["boundary"])
	for index, want := range []struct {
		contentType string
		body        string
	}{
		{contentType: "text/plain", body: plain},
		{contentType: "text/html", body: htmlBody},
	} {
		part, err := multipartReader.NextRawPart()
		if err != nil {
			t.Fatalf("read MIME part %d: %v", index+1, err)
		}
		partType, partParams, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
		if err != nil || partType != want.contentType || !strings.EqualFold(partParams["charset"], "UTF-8") {
			t.Fatalf("part %d Content-Type = %q; want %s with UTF-8", index+1, part.Header.Get("Content-Type"), want.contentType)
		}
		if got := part.Header.Get("Content-Transfer-Encoding"); got != "quoted-printable" {
			t.Fatalf("part %d transfer encoding = %q, want quoted-printable", index+1, got)
		}
		decoded, err := io.ReadAll(quotedprintable.NewReader(part))
		if err != nil {
			t.Fatalf("decode MIME part %d: %v", index+1, err)
		}
		if string(decoded) != want.body {
			t.Fatalf("part %d body = %q, want %q", index+1, decoded, want.body)
		}
	}
	if _, err := multipartReader.NextPart(); err != io.EOF {
		t.Fatalf("unexpected extra MIME part, error = %v", err)
	}
}

func TestSendNowRejectsHeaderInjectionInAddressFields(t *testing.T) {
	for _, test := range []struct {
		name    string
		prepare func(*Mailer, *Message)
	}{
		{
			name: "recipient",
			prepare: func(_ *Mailer, message *Message) {
				message.To = []string{"recipient@example.test\r\nBcc: attacker@example.test"}
			},
		},
		{
			name: "subject",
			prepare: func(_ *Mailer, message *Message) {
				message.Subject = "Status\r\nBcc: attacker@example.test"
			},
		},
		{
			name: "sender name",
			prepare: func(mailer *Mailer, _ *Message) {
				mailer.config.From.Name = "Scourli\r\nBcc: attacker@example.test"
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			mailer := NewMailer(&EmailConfig{
				FQDN: "scourli.example.test",
				From: FromConfig{Name: "Scourli", Email: "no-reply@example.test"},
			})
			mailer.transportAvailable.Store(true)
			message := NewMessage([]string{"recipient@example.test"}, "Service status", "Service status is healthy.")
			test.prepare(mailer, message)
			if err := mailer.SendNow(message); err == nil {
				t.Fatal("SendNow() accepted a CR/LF header injection")
			}
		})
	}
}

func TestBuildRawMessageUsesNumericDateZone(t *testing.T) {
	mailer := NewMailer(&EmailConfig{
		FQDN: "scourli.example.test",
		From: FromConfig{Name: "Scourli", Email: "no-reply@example.test"},
	})
	raw, err := mailer.buildRawMessage(NewMessage([]string{"recipient@example.test"}, "Status", "Healthy."), "recipient@example.test")
	if err != nil {
		t.Fatalf("buildRawMessage() error = %v", err)
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("parse message: %v", err)
	}
	date, err := time.Parse("Mon, 02 Jan 2006 15:04:05 -0700", parsed.Header.Get("Date"))
	if err != nil || date.IsZero() {
		t.Fatalf("Date = %q, %v; want RFC 5322 date with numeric zone", parsed.Header.Get("Date"), err)
	}
}
