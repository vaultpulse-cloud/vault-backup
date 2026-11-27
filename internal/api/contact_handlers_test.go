package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
)

func TestContactFormSendsToSupport(t *testing.T) {
	s := githubAuthTestServer()
	host, port, messages := testSMTP(t, false)
	s.cfg.SMTPHost, s.cfg.SMTPPort = host, port
	s.cfg.ContactFromEmail, s.cfg.ContactToEmail = "support@example.com", "support@example.com"
	w := httptest.NewRecorder()
	s.SubmitContactForm(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		`{"name":"Test Visitor","email":"visitor@example.com","company":"Example","topic":"Question\r\nBcc: attacker@example.com","message":"Can I restore a repository?"}`)))
	if w.Code != http.StatusAccepted {
		t.Fatalf("contact submission failed: %d %s", w.Code, w.Body)
	}
	message, err := mail.ReadMessage(strings.NewReader(<-messages))
	if err != nil {
		t.Fatal(err)
	}
	for header, want := range map[string]string{"To": "support@example.com", "From": "support@example.com", "Reply-To": "visitor@example.com"} {
		address, err := mail.ParseAddress(message.Header.Get(header))
		if err != nil || address.Address != want {
			t.Fatalf("%s = %v, %v; want %s", header, address, err, want)
		}
	}
	if message.Header.Get("Bcc") != "" {
		t.Fatal("topic must not inject message headers")
	}
	body, _ := io.ReadAll(message.Body)
	for _, want := range []string{"Test Visitor", "visitor@example.com", "Example", "Can I restore a repository?"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("message body missing %q", want)
		}
	}
}

func TestContactFormFailures(t *testing.T) {
	s := githubAuthTestServer()
	s.cfg.ContactFromEmail, s.cfg.ContactToEmail = "support@example.com", "support@example.com"
	valid := `{"name":"Visitor","email":"visitor@example.com","message":"Question"}`
	for _, body := range []string{
		`{"name":"Visitor","email":"invalid","message":"Question"}`,
		`{"email":"visitor@example.com","message":"Question"}`,
		valid + `{}`,
		valid + strings.Repeat(" ", maxContactPayloadBytes),
		`{"name":"Visitor","email":"visitor@example.com","message":"Question","to":"attacker@example.com"}`,
	} {
		w := httptest.NewRecorder()
		s.SubmitContactForm(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid payload status = %d", w.Code)
		}
	}
	w := httptest.NewRecorder()
	s.SubmitContactForm(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(valid)))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("missing SMTP must not report success")
	}
	host, port, messages := testSMTP(t, true)
	s.cfg.SMTPHost, s.cfg.SMTPPort = host, port
	w = httptest.NewRecorder()
	s.SubmitContactForm(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(valid)))
	if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "554") {
		t.Fatalf("SMTP failure must be explicit without exposing provider details: %d %s", w.Code, w.Body)
	}
	<-messages
}
