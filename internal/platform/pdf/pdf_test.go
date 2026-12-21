package pdf

import (
	"bytes"
	"testing"
	"time"
)

// pdfMagic is the first five bytes every valid PDF starts with ("%PDF-").
var pdfMagic = []byte("%PDF-")

func assertPDF(t *testing.T, kind ReportKind, data ReportData, label string) {
	t.Helper()
	b, err := Build(kind, data)
	if err != nil {
		t.Fatalf("%s: Build(%s) error: %v", label, kind, err)
	}
	if len(b) == 0 {
		t.Fatalf("%s: Build(%s) returned 0 bytes", label, kind)
	}
	if !bytes.HasPrefix(b, pdfMagic) {
		head := b
		if len(head) > 8 {
			head = head[:8]
		}
		t.Fatalf("%s: Build(%s) is not a PDF (first bytes %q)", label, kind, head)
	}
}

// TestBuild_Populated renders a fully-populated version of every report kind and asserts each is a
// real PDF (correct magic bytes, non-empty). This exercises the header, stat tiles, lines and the
// striped/totalled table paths.
func TestBuild_Populated(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC)
	base := ReportData{
		BusinessName: "Bukka Republic",
		BranchName:   "Lekki Phase 1",
		RangeLabel:   "Last 7 days · 15 Dec – 21 Dec",
		GeneratedAt:  now,
	}

	cases := []struct {
		kind ReportKind
		data ReportData
	}{
		{
			kind: KindSummary,
			data: withStats(base, []KV{
				{Label: "Gross sales", Value: "₦1,250,000.00"},
				{Label: "Orders", Value: "184"},
				{Label: "Avg order", Value: "₦6,793.48"},
			}),
		},
		{
			kind: KindItemSales,
			data: withTable(base, Table{
				Title:   "Top items",
				Columns: []string{"Item", "Qty", "Revenue"},
				Aligns:  []bool{false, true, true},
				Rows: []Row{
					{Cells: []string{"Jollof Rice & Chicken", "92", "₦552,000.00"}},
					{Cells: []string{"Suya Platter", "41", "₦287,000.00"}},
				},
				Totals: []string{"Total", "133", "₦839,000.00"},
			}),
		},
		{
			kind: KindPayments,
			data: withTable(base, Table{
				Title:   "Payments",
				Columns: []string{"Ref", "Method", "Amount"},
				Aligns:  []bool{false, false, true},
				Rows: []Row{
					{Cells: []string{"PS-1042", "Card", "₦12,500.00"}},
					{Cells: []string{"PS-1043", "Transfer", "₦8,000.00"}},
				},
			}),
		},
		{
			kind: KindWaiterCalls,
			data: withStats(base, []KV{
				{Label: "Total calls", Value: "57"},
				{Label: "Avg response", Value: "1m 48s"},
			}),
		},
		{
			kind: KindPrepTime,
			data: withLines(base, []KV{
				{Label: "Average prep time", Value: "7m 12s"},
				{Label: "Fastest station", Value: "Grill · 4m 05s"},
			}),
		},
	}

	for _, c := range cases {
		assertPDF(t, c.kind, c.data, "populated")
	}
}

// TestBuild_Empty renders every report kind with NO data and asserts the builder still produces a
// real PDF — the designed "no data for this period" page, never a blank or malformed file.
func TestBuild_Empty(t *testing.T) {
	empty := ReportData{
		BusinessName: "Bukka Republic",
		RangeLabel:   "Today · 21 Dec",
		GeneratedAt:  time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC),
	}
	if !empty.isEmpty() {
		t.Fatal("expected ReportData with no stats/lines/tables to be empty")
	}
	for _, k := range []ReportKind{KindSummary, KindItemSales, KindPayments, KindWaiterCalls, KindPrepTime} {
		assertPDF(t, k, empty, "empty")
	}
}

// TestBuild_EmptyTablesOmitted verifies that a table with no rows does not flip isEmpty when stats
// exist, and still renders a PDF (the empty table is simply omitted).
func TestBuild_EmptyTablesOmitted(t *testing.T) {
	data := ReportData{
		BusinessName: "Bukka Republic",
		RangeLabel:   "Last 30 days",
		GeneratedAt:  time.Now(),
		Stats:        []KV{{Label: "Gross sales", Value: "₦0.00"}},
		Tables:       []Table{{Title: "Top items", Columns: []string{"Item", "Qty"}, Rows: nil}},
	}
	if data.isEmpty() {
		t.Fatal("data with a stat should not be empty even if a table has no rows")
	}
	assertPDF(t, KindItemSales, data, "empty-table-omitted")
}

func withStats(base ReportData, s []KV) ReportData  { base.Stats = s; return base }
func withLines(base ReportData, l []KV) ReportData  { base.Lines = l; return base }
func withTable(base ReportData, t Table) ReportData { base.Tables = []Table{t}; return base }
