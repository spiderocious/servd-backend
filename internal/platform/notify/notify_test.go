package notify

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"servd/backend/internal/platform/mail"
)

func sampleBooking() mail.Booking {
	return mail.Booking{
		ID: "675d7c1e9f1b2a0012ab34cd", RequestID: "req-1", Source: "landing-page",
		Name: "Adaeze Okafor", Email: "adaeze@example.com", Phone: "0803 000 0000",
		Restaurant: "Peppersoup Villa", Type: "cafe", Tables: "11-25", Locations: "1",
		Plan: "pro", Mode: "video_call",
		StartsAt:  time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC),
		CreatedAt: time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC),
	}
}

// TestResendWireFormat stands up a stub Resend endpoint and asserts the exact JSON we send:
// bearer auth, recipients, reply_to, subject, html/text, and a base64 .ics attachment.
func TestResendWireFormat(t *testing.T) {
	var gotAuth string
	var body resendRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/emails" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("bad JSON sent to resend: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"stub-id-123"}`))
	}))
	defer srv.Close()

	sender := NewResend("re_testkey", withResendBaseURL(srv.URL), withResendHTTPClient(srv.Client()))
	n := New(sender, Config{
		From:           "Servd <no-reply@getservd.io>",
		TeamRecipients: []string{"feranmi@getservd.io", "tariq@getservd.io"},
		AssetBase:      "https://getservd.io/email",
		SiteURL:        "https://getservd.io",
	}, nil)

	if err := n.SendBookingEmails(context.Background(), sampleBooking()); err != nil {
		t.Fatalf("SendBookingEmails: %v", err)
	}

	if gotAuth != "Bearer re_testkey" {
		t.Errorf("auth header = %q, want Bearer re_testkey", gotAuth)
	}
	// body is the LAST request (the team email). Assert its shape.
	if body.From != "Servd <no-reply@getservd.io>" {
		t.Errorf("from = %q", body.From)
	}
	if strings.Join(body.To, ",") != "feranmi@getservd.io,tariq@getservd.io" {
		t.Errorf("team To = %v, want both recipients", body.To)
	}
	if body.ReplyTo != "adaeze@example.com" {
		t.Errorf("team reply_to = %q, want the customer address", body.ReplyTo)
	}
	if !strings.HasPrefix(body.Subject, "New demo:") {
		t.Errorf("team subject = %q", body.Subject)
	}
	if len(body.Attachments) != 1 || body.Attachments[0].Filename != mail.CalendarFile {
		t.Fatalf("expected one %s attachment, got %+v", mail.CalendarFile, body.Attachments)
	}
	dec, err := base64.StdEncoding.DecodeString(body.Attachments[0].Content)
	if err != nil {
		t.Fatalf("attachment not valid base64: %v", err)
	}
	if !strings.Contains(string(dec), "BEGIN:VCALENDAR") {
		t.Errorf("attachment is not an ICS calendar: %q", string(dec)[:40])
	}
}

// TestResendCustomerReplyTo checks the customer email's Reply-To is the team inbox.
func TestResendCustomerReplyTo(t *testing.T) {
	var customer *resendRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b resendRequest
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &b)
		if len(b.To) == 1 && b.To[0] == "adaeze@example.com" {
			cp := b
			customer = &cp
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"ok"}`))
	}))
	defer srv.Close()

	sender := NewResend("k", withResendBaseURL(srv.URL), withResendHTTPClient(srv.Client()))
	n := New(sender, Config{From: "Servd <no-reply@getservd.io>", TeamRecipients: []string{"team@getservd.io"}}, nil)
	if err := n.SendBookingEmails(context.Background(), sampleBooking()); err != nil {
		t.Fatal(err)
	}
	if customer == nil {
		t.Fatal("customer email was never sent")
	}
	if customer.ReplyTo != "team@getservd.io" {
		t.Errorf("customer reply_to = %q, want the team inbox", customer.ReplyTo)
	}
}

// TestResendSurfacesHTTPError makes sure a non-2xx from Resend becomes an error (so the caller
// logs it), without leaking the API key.
func TestResendSurfacesHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"message":"domain not verified"}`))
	}))
	defer srv.Close()

	sender := NewResend("re_secret", withResendBaseURL(srv.URL), withResendHTTPClient(srv.Client()))
	err := sender.Send(context.Background(), Email{From: "x", To: []string{"a@b.co"}, Subject: "s"})
	if err == nil {
		t.Fatal("expected an error on HTTP 422")
	}
	if strings.Contains(err.Error(), "re_secret") {
		t.Errorf("error must not leak the API key: %v", err)
	}
	if !strings.Contains(err.Error(), "domain not verified") {
		t.Errorf("error should surface the provider message: %v", err)
	}
}

// TestNoopNeverErrors confirms the fallback sender always succeeds.
func TestNoopNeverErrors(t *testing.T) {
	if err := NewNoop(nil).Send(context.Background(), Email{To: []string{"a@b.co"}}); err != nil {
		t.Fatalf("noop send should never error: %v", err)
	}
}
