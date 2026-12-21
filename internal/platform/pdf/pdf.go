// Package pdf renders owner report PDFs with maroto/v2 — a pure-Go, CGO-free generator, so the deploy
// image stays a ~15 MB static Alpine binary (no headless Chrome). The layout mirrors the design
// language of the transactional email templates: a branded header (business name + report title +
// range + generated-at), clean KPI tiles or a striped table, a totals row, and a page-numbered footer.
//
// The builder is strict about data (note-01 #11): every value comes from a real report field via the
// typed ReportData below — there is NO placeholder/sample text, money is currency-formatted, empty
// sections are omitted, and an empty report renders a *designed* "no data" page rather than a blank or
// garbage PDF.
package pdf

import (
	"fmt"
	"time"

	"github.com/johnfercher/maroto/v2"
	"github.com/johnfercher/maroto/v2/pkg/components/text"
	"github.com/johnfercher/maroto/v2/pkg/consts/align"
	"github.com/johnfercher/maroto/v2/pkg/consts/fontstyle"
	"github.com/johnfercher/maroto/v2/pkg/core"
	"github.com/johnfercher/maroto/v2/pkg/props"
)

// ReportKind identifies which report a PDF renders. Mirrors the report_export_job.report_kind check.
type ReportKind string

const (
	KindSummary     ReportKind = "summary"
	KindItemSales   ReportKind = "item_sales"
	KindPayments    ReportKind = "payments"
	KindWaiterCalls ReportKind = "waiter_calls"
	KindPrepTime    ReportKind = "prep_time"
)

// Title is the human report name shown on the page and in the email.
func (k ReportKind) Title() string {
	switch k {
	case KindSummary:
		return "Sales summary"
	case KindItemSales:
		return "Item sales"
	case KindPayments:
		return "Payments"
	case KindWaiterCalls:
		return "Waiter calls"
	case KindPrepTime:
		return "Kitchen prep time"
	default:
		return "Report"
	}
}

// Valid reports whether k is a known report kind.
func (k ReportKind) Valid() bool {
	switch k {
	case KindSummary, KindItemSales, KindPayments, KindWaiterCalls, KindPrepTime:
		return true
	default:
		return false
	}
}

// KV is one label/value stat tile or line.
type KV struct {
	Label string
	Value string
}

// Row is one row of a table report (already formatted strings — no raw ints reach the PDF).
type Row struct {
	Cells []string
}

// Table is a titled, column-headed set of rows with an optional totals row.
type Table struct {
	Title   string
	Columns []string
	// Aligns is parallel to Columns: true = right-align (numbers). Empty → all left.
	Aligns []bool
	Rows   []Row
	// Totals, when non-empty, renders as a bold summary row (parallel to Columns).
	Totals []string
}

// ReportData is everything a report PDF needs, decoupled from the report module's view types so the
// pdf package imports nothing from modules (no cycle). The caller (the export service) maps a *View
// onto this. All strings are final display text.
type ReportData struct {
	BusinessName string
	BranchName   string // optional
	RangeLabel   string // e.g. "Last 7 days · 15 Dec – 21 Dec"
	GeneratedAt  time.Time

	// Headline stat tiles (e.g. Gross sales, Orders, Avg order). Rendered as a tile grid.
	Stats []KV
	// Optional detail tables (item sales, payments). Empty tables are omitted.
	Tables []Table
	// Optional plain label/value lines under the tiles (e.g. prep-time breakdown).
	Lines []KV
}

// isEmpty reports whether there is genuinely nothing to show — then Build renders the designed empty
// page instead of a document full of zeros.
func (d ReportData) isEmpty() bool {
	if len(d.Stats) > 0 || len(d.Lines) > 0 {
		return false
	}
	for _, t := range d.Tables {
		if len(t.Rows) > 0 {
			return false
		}
	}
	return true
}

// --- Servd brand palette (the design tokens, as RGB) --------------------------------------------
var (
	brand     = &props.Color{Red: 30, Green: 58, Blue: 138}   // --color-brand #1e3a8a
	ink       = &props.Color{Red: 31, Green: 29, Blue: 26}    // --color-text #1f1d1a
	muted     = &props.Color{Red: 134, Green: 132, Blue: 127} // --color-text-muted #86847f
	hairline  = &props.Color{Red: 225, Green: 224, Blue: 220} // --color-border #e1e0dc
	tileFill  = &props.Color{Red: 245, Green: 245, Blue: 244} // --color-page #f5f5f4
	stripeFill = &props.Color{Red: 249, Green: 249, Blue: 248}
	white     = &props.Color{Red: 255, Green: 255, Blue: 255}
)

// Build renders a report PDF and returns its bytes. kind drives the layout; data supplies every value.
func Build(kind ReportKind, data ReportData) ([]byte, error) {
	m := maroto.New(buildConfig(kind))

	addHeader(m, kind, data)

	if data.isEmpty() {
		addEmptyState(m, kind, data)
	} else {
		if len(data.Stats) > 0 {
			addStatTiles(m, data.Stats)
		}
		for _, kv := range data.Lines {
			addLine(m, kv)
		}
		for _, t := range data.Tables {
			if len(t.Rows) == 0 {
				continue // hide empty sections (note-01)
			}
			addTable(m, t)
		}
	}

	doc, err := m.Generate()
	if err != nil {
		return nil, fmt.Errorf("pdf generate: %w", err)
	}
	return doc.GetBytes(), nil
}

// addLine renders one "Label …… Value" row.
func addLine(m core.Maroto, kv KV) {
	m.AddRow(7,
		text.NewCol(7, kv.Label, props.Text{Size: 10, Color: muted, Top: 1}),
		text.NewCol(5, kv.Value, props.Text{Size: 10, Style: fontstyle.Bold, Color: ink, Align: align.Right, Top: 1}),
	)
}
