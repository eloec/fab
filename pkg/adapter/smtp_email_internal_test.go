package adapter

import (
	"context"
	"net/smtp"
	"strings"
	"testing"
)

// White-box test: inject a fake send func so no SMTP server is needed
// (elo_testing.md §6 — unit tests never hit real providers).
func TestSMTPEmailSendWiresAddressAndMessage(t *testing.T) {
	s, err := NewSMTPEmail(Config{
		"host":     "mail.acme.test",
		"port":     2525,
		"username": "bot",
		"password": "pw",
		"from":     "noreply@acme.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	var gotAddr, gotFrom string
	var gotTo []string
	var gotMsg []byte
	s.send = func(addr string, _ smtp.Auth, from string, to []string, msg []byte) error {
		gotAddr, gotFrom, gotTo, gotMsg = addr, from, to, msg
		return nil
	}
	id, err := s.Send(context.Background(), Email{
		To:       []string{"fde@acme.test"},
		Subject:  "build failed",
		TextBody: "MISSING_LAYER_DEPENDENCY",
	})
	if err != nil || id == "" {
		t.Fatalf("send: %q %v", id, err)
	}
	if gotAddr != "mail.acme.test:2525" {
		t.Errorf("addr: %q", gotAddr)
	}
	if gotFrom != "noreply@acme.test" || len(gotTo) != 1 || gotTo[0] != "fde@acme.test" {
		t.Errorf("envelope: %q %v", gotFrom, gotTo)
	}
	body := string(gotMsg)
	for _, want := range []string{"Subject: build failed", "To: fde@acme.test", "MISSING_LAYER_DEPENDENCY", "text/plain"} {
		if !strings.Contains(body, want) {
			t.Errorf("message missing %q:\n%s", want, body)
		}
	}
}

func TestSMTPEmailConfigErrors(t *testing.T) {
	if _, err := NewSMTPEmail(Config{}); err == nil {
		t.Error("missing host should fail at construction")
	}
	s, _ := NewSMTPEmail(Config{"host": "h"})
	if _, err := s.Send(context.Background(), Email{To: []string{"a@x"}}); err == nil {
		t.Error("no From anywhere should fail")
	}
	if _, err := s.Send(context.Background(), Email{From: "a@x"}); err == nil {
		t.Error("no recipients should fail")
	}
}

func TestSMTPHTMLBodyWins(t *testing.T) {
	msg := formatEmailMessage("a@x", Email{To: []string{"b@x"}, TextBody: "text", HTMLBody: "<b>html</b>"})
	if !strings.Contains(string(msg), "text/html") || !strings.Contains(string(msg), "<b>html</b>") {
		t.Errorf("html body should win:\n%s", msg)
	}
}
