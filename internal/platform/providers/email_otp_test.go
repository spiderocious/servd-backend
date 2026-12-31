package providers

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
)

// captureEmailer records the last message sent and can be scripted to fail.
type captureEmailer struct {
	last    Email
	sent    int
	failErr error
}

func (c *captureEmailer) Name() string { return "capture" }
func (c *captureEmailer) SendEmail(_ context.Context, msg Email) error {
	if c.failErr != nil {
		return c.failErr
	}
	c.last = msg
	c.sent++
	return nil
}

func newEmailOtpForTest(em Emailer) OtpSender {
	return NewEmailOtpSender(em, "https://getservd.io/email", "https://getservd.io", "https://accounts.getservd.io", slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestEmailOtpSender_SendsCodeAsEmail(t *testing.T) {
	em := &captureEmailer{}
	s := newEmailOtpForTest(em)
	if err := s.SendOTP(context.Background(), Recipient{Channel: "email", Address: "ada@shop.com"}, "216763"); err != nil {
		t.Fatalf("send: %v", err)
	}
	if em.sent != 1 {
		t.Fatalf("expected one email sent, got %d", em.sent)
	}
	if len(em.last.To) != 1 || em.last.To[0] != "ada@shop.com" {
		t.Fatalf("wrong recipient: %+v", em.last.To)
	}
	// the code must be present in both the HTML and the text body
	if !strings.Contains(em.last.HTML, "216763") || !strings.Contains(em.last.Text, "216763") {
		t.Fatalf("code missing from body: html=%q text=%q", em.last.HTML, em.last.Text)
	}
	if em.last.Subject == "" {
		t.Fatalf("subject should not be empty")
	}
	if s.Name() != "email" {
		t.Fatalf("name = %q, want email", s.Name())
	}
}

func TestEmailOtpSender_DefaultsBlankChannelToEmail(t *testing.T) {
	em := &captureEmailer{}
	s := newEmailOtpForTest(em)
	// an empty channel (the identity module sends Channel:"email", but be lenient) still sends.
	if err := s.SendOTP(context.Background(), Recipient{Address: "x@y.com"}, "000111"); err != nil {
		t.Fatalf("blank channel should default to email: %v", err)
	}
	if em.sent != 1 {
		t.Fatalf("expected one email sent, got %d", em.sent)
	}
}

func TestEmailOtpSender_RejectsNonEmailChannel(t *testing.T) {
	em := &captureEmailer{}
	s := newEmailOtpForTest(em)
	err := s.SendOTP(context.Background(), Recipient{Channel: "sms", Address: "+2348000000000"}, "123456")
	if err == nil {
		t.Fatal("sms channel should error (no SMS sender wired)")
	}
	if em.sent != 0 {
		t.Fatalf("nothing should be sent for an unsupported channel, got %d", em.sent)
	}
}

func TestEmailOtpSender_RejectsEmptyAddress(t *testing.T) {
	s := newEmailOtpForTest(&captureEmailer{})
	if err := s.SendOTP(context.Background(), Recipient{Channel: "email", Address: ""}, "123456"); err == nil {
		t.Fatal("empty address should error")
	}
}

func TestEmailOtpSender_PropagatesEmailerFailure(t *testing.T) {
	em := &captureEmailer{failErr: errors.New("resend down")}
	s := newEmailOtpForTest(em)
	err := s.SendOTP(context.Background(), Recipient{Channel: "email", Address: "x@y.com"}, "123456")
	if err == nil || !strings.Contains(err.Error(), "resend down") {
		t.Fatalf("emailer failure should surface, got %v", err)
	}
}
