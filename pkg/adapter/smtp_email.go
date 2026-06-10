package adapter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/smtp"
	"strings"
)

// SMTPEmail is the stdlib (net/smtp) EmailFacade implementation — the real
// provider-free counterpart to ses/sendgrid/mailgun (elo_adapters.md §2).
// Useful against a local relay (mailhog, maildev) in dev or any plain SMTP
// endpoint in production.
type SMTPEmail struct {
	host     string
	port     int
	username string
	password string
	from     string

	// send is swappable for tests — defaults to smtp.SendMail.
	send func(addr string, a smtp.Auth, from string, to []string, msg []byte) error
}

// NewSMTPEmail builds the adapter from config: host (required), port
// (default 587), username/password (optional — enables PLAIN auth), from
// (default sender when the message leaves From empty).
func NewSMTPEmail(cfg Config) (*SMTPEmail, error) {
	host, err := cfg.Require("host")
	if err != nil {
		return nil, fmt.Errorf("smtp: %w", err)
	}
	return &SMTPEmail{
		host:     host,
		port:     cfg.GetInt("port", 587),
		username: cfg.Get("username", ""),
		password: cfg.Get("password", ""),
		from:     cfg.Get("from", ""),
		send:     smtp.SendMail,
	}, nil
}

// Facade returns FacadeEmail.
func (*SMTPEmail) Facade() Facade { return FacadeEmail }

// Name returns "smtp".
func (*SMTPEmail) Name() string { return "smtp" }

// Send delivers msg via SMTP and returns a content-derived message ID.
func (s *SMTPEmail) Send(_ context.Context, msg Email) (string, error) {
	from := msg.From
	if from == "" {
		from = s.from
	}
	if from == "" {
		return "", fmt.Errorf("smtp: no From address (set adapters.email_config.from or msg.From)")
	}
	if len(msg.To) == 0 {
		return "", fmt.Errorf("smtp: no recipients")
	}
	var auth smtp.Auth
	if s.username != "" {
		auth = smtp.PlainAuth("", s.username, s.password, s.host)
	}
	body := formatEmailMessage(from, msg)
	addr := fmt.Sprintf("%s:%d", s.host, s.port)
	if err := s.send(addr, auth, from, msg.To, body); err != nil {
		return "", fmt.Errorf("smtp: send: %w", err)
	}
	sum := sha256.Sum256(body)
	return "smtp-" + hex.EncodeToString(sum[:8]), nil
}

// formatEmailMessage renders the RFC 5322 wire format. HTMLBody wins when
// both bodies are set — that matches what ses/sendgrid do with a single-part
// message.
func formatEmailMessage(from string, msg Email) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", from)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(msg.To, ", "))
	fmt.Fprintf(&b, "Subject: %s\r\n", msg.Subject)
	for k, v := range msg.Headers {
		fmt.Fprintf(&b, "%s: %s\r\n", k, v)
	}
	body := msg.TextBody
	contentType := "text/plain; charset=utf-8"
	if msg.HTMLBody != "" {
		body = msg.HTMLBody
		contentType = "text/html; charset=utf-8"
	}
	fmt.Fprintf(&b, "MIME-Version: 1.0\r\nContent-Type: %s\r\n\r\n%s", contentType, body)
	return []byte(b.String())
}

func init() {
	Default().Register(FacadeEmail, "smtp", func(cfg Config) (Adapter, error) {
		return NewSMTPEmail(cfg)
	})
}
