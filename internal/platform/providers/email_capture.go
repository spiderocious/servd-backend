package providers

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// CaptureEmailer is a dev/test Emailer that writes every rendered email (HTML + text + a headers
// sidecar) to a directory instead of sending it. It exists so a local run can trigger real emails
// through the real service → outbox → worker path and then inspect exactly what would have gone out —
// subject, recipient, and every link — without a mail provider or a real inbox. It is selected only
// when provider.email="capture" AND MAIL_CAPTURE_DIR is set, so it can never activate in production.
//
// Files are named <seq>-<kind-ish>.{html,txt,headers}. The "kind-ish" is derived from the subject so
// the capture dir is browsable; the authoritative kind is in the .headers sidecar.
type CaptureEmailer struct {
	dir string
	log *slog.Logger
	seq atomic.Int64
}

// NewCaptureEmailer builds the capture emailer writing to dir (created if missing).
func NewCaptureEmailer(dir string, log *slog.Logger) (*CaptureEmailer, bool) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, false
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		if log != nil {
			log.Warn("email capture: cannot create dir", "dir", dir, "err", err.Error())
		}
		return nil, false
	}
	return &CaptureEmailer{dir: dir, log: log}, true
}

func (c *CaptureEmailer) Name() string { return "capture" }

func (c *CaptureEmailer) SendEmail(_ context.Context, msg Email) error {
	n := c.seq.Add(1)
	slug := subjectSlug(msg.Subject)
	base := fmt.Sprintf("%04d-%s", n, slug)
	stamp := time.Now().UTC().Format(time.RFC3339Nano)

	headers := fmt.Sprintf("seq: %d\nreceived: %s\nto: %s\nsubject: %s\n",
		n, stamp, strings.Join(msg.To, ", "), msg.Subject)

	if err := os.WriteFile(filepath.Join(c.dir, base+".headers"), []byte(headers), 0o644); err != nil {
		return fmt.Errorf("email capture: write headers: %w", err)
	}
	if err := os.WriteFile(filepath.Join(c.dir, base+".html"), []byte(msg.HTML), 0o644); err != nil {
		return fmt.Errorf("email capture: write html: %w", err)
	}
	if err := os.WriteFile(filepath.Join(c.dir, base+".txt"), []byte(msg.Text), 0o644); err != nil {
		return fmt.Errorf("email capture: write text: %w", err)
	}
	if c.log != nil {
		c.log.Info("email captured", "seq", n, "to", msg.To, "subject", msg.Subject, "file", base)
	}
	return nil
}

// subjectSlug turns an email subject into a short filename-safe slug.
func subjectSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
		if b.Len() >= 40 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "email"
	}
	return out
}
