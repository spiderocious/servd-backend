package business

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"servd/backend/internal/platform/exportjob"
	"servd/backend/internal/platform/pdf"
)

// ProducerKey is the registry key the audit-export renderer registers under on the shared export
// engine (internal/platform/exportjob). The business module is the "audit" producer: the owner
// Settings → Audit log "Export" button used to be a fake toast (note-01 #11) — it now enqueues a real
// PDF render through the same engine the reports use. No new table/queue/worker.
const ProducerKey = "audit"

// auditRenderer turns an audit-log export job into a PDF. It owns ONLY the audit-specific render
// logic; the async machinery lives in exportjob.
type auditRenderer struct {
	svc *service
	now func() time.Time
}

// NewRenderer builds the audit export producer over the business service.
func NewRenderer(svc *service) exportjob.Renderer {
	return &auditRenderer{svc: svc, now: time.Now}
}

// auditParams is the audit producer's render inputs (the opaque `params` JSON on the job row).
type auditParams struct {
	Action string `json:"action,omitempty"` // exact action filter; "" = all
	Since  string `json:"since,omitempty"`  // RFC3339 lower bound; "" = all time
	Limit  int64  `json:"limit,omitempty"`  // 0 ⇒ engine/lib default
}

const auditKind = "log"

// ValidKind — the audit producer renders a single kind ("log").
func (r *auditRenderer) ValidKind(k string) bool { return k == auditKind }

// Title is the artifact name (ready email + job view).
func (r *auditRenderer) Title(string) string { return "Audit log" }

// Render builds the audit-log PDF for the job's business + filters.
func (r *auditRenderer) Render(ctx context.Context, job exportjob.Job) (exportjob.Artifact, error) {
	var p auditParams
	if job.Params != "" {
		_ = json.Unmarshal([]byte(job.Params), &p)
	}
	q := AuditQuery{Action: strings.TrimSpace(p.Action), Limit: p.Limit}
	if p.Since != "" {
		if t, err := time.Parse(time.RFC3339, p.Since); err == nil {
			q.Since = t
		}
	}

	res := r.svc.ListAudit(ctx, job.BusinessID, q)
	if !res.IsOk() {
		return exportjob.Artifact{}, fmt.Errorf("audit list: %s", res.Failure().Code.Identity)
	}

	now := r.now
	if now == nil {
		now = time.Now
	}
	data := pdf.ReportData{
		BusinessName: firstNonEmpty(job.BusinessName, "Servd"),
		RangeLabel:   auditRangeLabel(q),
		GeneratedAt:  now().UTC(),
	}

	if job.Report != nil {
		for _, st := range []exportjob.Stage{exportjob.StageProcessing, exportjob.StageGenerating} {
			if err := job.Report(ctx, st); err != nil {
				return exportjob.Artifact{}, err
			}
		}
	}

	events := res.Value()
	if len(events) > 0 {
		// Newest first (the read model already sorts, but don't rely on it for a document of record).
		sort.SliceStable(events, func(i, j int) bool { return events[i].At.After(events[j].At) })
		tbl := pdf.Table{
			Title:   "Audit events",
			Columns: []string{"Time", "Person", "Action", "Details", "Where"},
			Aligns:  []bool{false, false, false, false, false},
		}
		for _, e := range events {
			tbl.Rows = append(tbl.Rows, pdf.Row{Cells: []string{
				e.At.UTC().Format("2006-01-02 15:04"),
				actorLabel(e),
				humaniseAction(e.Action),
				summariseDetails(e.Details),
				e.Where,
			}})
		}
		data.Tables = []pdf.Table{tbl}
	}

	doc, err := pdf.Build(pdf.KindSummary, data) // audit uses the generic table layout
	if err != nil {
		return exportjob.Artifact{}, fmt.Errorf("render audit pdf: %w", err)
	}
	return exportjob.Artifact{
		Bytes:       doc,
		ContentType: "application/pdf",
		Filename:    "audit-log.pdf",
	}, nil
}

// EncodeParams builds the audit export params JSON from the request query (used by the controller).
func EncodeParams(action, since string, limit int64) string {
	b, _ := json.Marshal(auditParams{Action: strings.TrimSpace(action), Since: strings.TrimSpace(since), Limit: limit})
	return string(b)
}

// AuditExportKind is the single kind this producer renders (the controller passes it to the engine).
func AuditExportKind() string { return auditKind }

// --- small render helpers ---------------------------------------------------------------------

func auditRangeLabel(q AuditQuery) string {
	if !q.Since.IsZero() {
		return "Since " + q.Since.UTC().Format("2 Jan 2006")
	}
	if q.Action != "" {
		return "Action: " + humaniseAction(q.Action)
	}
	return "All recorded events"
}

func actorLabel(e AuditView) string {
	if e.ActorID == "" || e.ActorID == "system" {
		return "System"
	}
	if e.ActorRole != "" {
		return e.ActorRole
	}
	return e.ActorID
}

// humaniseAction turns "refund_issued" into "Refund issued".
func humaniseAction(a string) string {
	a = strings.ReplaceAll(a, "_", " ")
	if a == "" {
		return a
	}
	return strings.ToUpper(a[:1]) + a[1:]
}

// summariseDetails renders the details map as a compact "k: v, k: v" string (sorted keys, so the
// document is deterministic). Long values are truncated so a row stays on one line.
func summariseDetails(m map[string]any) string {
	if len(m) == 0 {
		return "—"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := fmt.Sprintf("%v", m[k])
		if len(v) > 40 {
			v = v[:39] + "…"
		}
		parts = append(parts, k+": "+v)
	}
	out := strings.Join(parts, ", ")
	if len(out) > 80 {
		out = out[:79] + "…"
	}
	return out
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
