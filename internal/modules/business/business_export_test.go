package business

import (
	"bytes"
	"context"
	"testing"
	"time"

	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/exportjob"

	"github.com/google/uuid"
)

// stubAuditReader returns a fixed event list.
type stubAuditReader struct{ events []audit.Event }

func (s stubAuditReader) List(context.Context, audit.Query) ([]audit.Event, error) {
	return s.events, nil
}

func newAuditRenderer(events []audit.Event) exportjob.Renderer {
	svc := NewService(nil, stubAuditReader{events: events}) // ListAudit only touches the audit reader
	return NewRenderer(svc)
}

func assertAuditPDF(t *testing.T, events []audit.Event, label string) {
	t.Helper()
	r := newAuditRenderer(events)
	if !r.ValidKind(AuditExportKind()) {
		t.Fatalf("%s: ValidKind(%q) = false", label, AuditExportKind())
	}
	art, err := r.Render(context.Background(), exportjob.Job{
		ID:           uuid.New(),
		BusinessID:   uuid.New(),
		RequestedBy:  uuid.New(),
		BusinessName: "Bukka Republic",
		Kind:         AuditExportKind(),
		Params:       `{}`,
	})
	if err != nil {
		t.Fatalf("%s: Render: %v", label, err)
	}
	if art.ContentType != "application/pdf" {
		t.Fatalf("%s: content type = %q", label, art.ContentType)
	}
	if !bytes.HasPrefix(art.Bytes, []byte("%PDF-")) {
		t.Fatalf("%s: not a PDF", label)
	}
}

func TestAuditRenderer_Populated(t *testing.T) {
	assertAuditPDF(t, []audit.Event{
		{ID: "1", Actor: audit.Actor{UserID: "u1", Role: "owner"}, Action: "refund_issued",
			Details: map[string]any{"amount": 5000, "ref": "PS-1042"}, Where: "web·Lagos", At: time.Now().Add(-time.Hour)},
		{ID: "2", Actor: audit.Actor{UserID: "system"}, Action: "payout_settled",
			Where: "automatic", At: time.Now().Add(-2 * time.Hour)},
	}, "populated")
}

func TestAuditRenderer_Empty(t *testing.T) {
	// No events → the designed empty page, still a real PDF.
	assertAuditPDF(t, nil, "empty")
}

func TestAuditRenderer_BadKindRejected(t *testing.T) {
	r := newAuditRenderer(nil)
	if r.ValidKind("summary") {
		t.Fatal("audit renderer must reject non-audit kinds")
	}
}
