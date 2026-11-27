package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/mail"
	"strings"
	"time"
)

const maxContactPayloadBytes = 16 << 10

type ContactRequest struct {
	Name    string `json:"name"`
	Email   string `json:"email"`
	Company string `json:"company"`
	Topic   string `json:"topic"`
	Message string `json:"message"`
}

// SubmitContactForm emails public website enquiries to the configured support
// mailbox. It is intentionally unauthenticated because it is used from the
// landing page.
func (s *Server) SubmitContactForm(w http.ResponseWriter, r *http.Request) {
	var req ContactRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxContactPayloadBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		jsonError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	req.Name = strings.TrimSpace(req.Name)
	req.Email = strings.TrimSpace(req.Email)
	req.Company = strings.TrimSpace(req.Company)
	req.Topic = strings.TrimSpace(req.Topic)
	req.Message = strings.TrimSpace(req.Message)

	if req.Name == "" || req.Email == "" || req.Message == "" {
		jsonError(w, http.StatusBadRequest, "Name, email, and message are required")
		return
	}
	if len(req.Name) > 120 || len(req.Email) > 254 || len(req.Company) > 160 || len(req.Topic) > 120 || len(req.Message) > 5000 {
		jsonError(w, http.StatusBadRequest, "Contact form input is too long")
		return
	}

	replyTo, err := mail.ParseAddress(req.Email)
	if err != nil || replyTo.Address != req.Email {
		jsonError(w, http.StatusBadRequest, "Valid email is required")
		return
	}

	if s.cfg.SMTPHost == "" {
		jsonError(w, http.StatusServiceUnavailable, "Contact form email delivery is not configured")
		return
	}

	if err := s.sendContactEmail(req, *replyTo); err != nil {
		log.Printf("Contact form email delivery failed: %v", err)
		jsonError(w, http.StatusBadGateway, "Could not send your message. Please contact your administrator.")
		return
	}

	jsonResponse(w, http.StatusAccepted, map[string]string{"message": "Thanks, we will get back to you soon."})
}

func (s *Server) sendContactEmail(req ContactRequest, replyTo mail.Address) error {
	from := mail.Address{Name: "Vault Backup Contact", Address: s.cfg.ContactFromEmail}
	to := mail.Address{Address: s.cfg.ContactToEmail}
	subject := "New Vault Backup contact request"
	if req.Topic != "" {
		subject = fmt.Sprintf("%s: %s", subject, sanitizeHeaderValue(req.Topic))
	}

	body := bytes.Buffer{}
	body.WriteString(fmt.Sprintf("New contact request submitted at %s\n\n", time.Now().UTC().Format(time.RFC3339)))
	body.WriteString(fmt.Sprintf("Name: %s\n", req.Name))
	body.WriteString(fmt.Sprintf("Email: %s\n", replyTo.Address))
	if req.Company != "" {
		body.WriteString(fmt.Sprintf("Company: %s\n", req.Company))
	}
	if req.Topic != "" {
		body.WriteString(fmt.Sprintf("Topic: %s\n", req.Topic))
	}
	body.WriteString("\nMessage:\n")
	body.WriteString(req.Message)
	body.WriteString("\n")

	msg := bytes.Buffer{}
	msg.WriteString(fmt.Sprintf("From: %s\r\n", from.String()))
	msg.WriteString(fmt.Sprintf("To: %s\r\n", to.String()))
	msg.WriteString(fmt.Sprintf("Reply-To: %s\r\n", replyTo.String()))
	msg.WriteString(fmt.Sprintf("Subject: %s\r\n", mime.QEncoding.Encode("UTF-8", subject)))
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	msg.WriteString("\r\n")
	msg.WriteString(strings.ReplaceAll(strings.ReplaceAll(body.String(), "\r\n", "\n"), "\n", "\r\n"))

	return s.sendEmail(from.Address, to.Address, msg.Bytes())
}

func sanitizeHeaderValue(value string) string {
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	return strings.TrimSpace(value)
}
