// Invoice PDF rendering (note-01 #11 "fake CSV exports → real documents", sprint 019 F4 email 10).
//
// A subscription invoice/receipt as a branded, print-ready A4 PDF, in the same design language as the
// report PDFs and the transactional emails: brand wordmark, an "INVOICE" / "RECEIPT" title keyed to
// status, a bill-from / bill-to block, a single-line charge table with a subtotal → VAT → total
// summary, and a payment-details footer. Pure-Go (maroto/v2) — no headless Chrome, so the deploy image
// stays a small static Alpine binary.
//
// Every value is supplied by the caller via the typed InvoiceData (mapped from the real db.Invoice +
// business/plan rows). There is NO placeholder text: money is already currency-formatted, optional
// lines are omitted when empty.
package pdf

import (
	"fmt"
	"time"

	"github.com/johnfercher/maroto/v2"
	"github.com/johnfercher/maroto/v2/pkg/components/col"
	"github.com/johnfercher/maroto/v2/pkg/components/text"
	"github.com/johnfercher/maroto/v2/pkg/config"
	"github.com/johnfercher/maroto/v2/pkg/consts/align"
	"github.com/johnfercher/maroto/v2/pkg/consts/border"
	"github.com/johnfercher/maroto/v2/pkg/consts/fontstyle"
	"github.com/johnfercher/maroto/v2/pkg/consts/linestyle"
	"github.com/johnfercher/maroto/v2/pkg/core"
	"github.com/johnfercher/maroto/v2/pkg/props"
)

// InvoiceData is everything an invoice PDF needs, decoupled from the subscription module's view types
// so the pdf package imports nothing from modules (no cycle). All strings are final display text.
type InvoiceData struct {
	// Header
	Number      string    // human invoice reference, e.g. "SRV-01042"
	Status      string    // "paid" | "open" | "failed" — drives the title + status chip
	IssuedAt    time.Time // invoice/receipt date
	PaidAt      *time.Time // when it was paid (receipts only)

	// Bill-to (the customer)
	BusinessName string
	BillingEmail string // billing contact, else the owner's account email

	// The charge
	PlanName    string // e.g. "Growth — Monthly"
	PeriodLabel string // e.g. "3 Jan – 2 Feb 2027"
	Subtotal    string // ex-VAT, currency-formatted
	VatLabel    string // e.g. "VAT (7.5%)"
	VatAmount   string // currency-formatted
	Total       string // currency-formatted

	// Payment details (omitted when empty)
	Method        string // e.g. "Card ending 4417"
	PaymentRef    string // provider/payment reference
	NextRenewal   string // e.g. "3 February 2027" (open/active only)
}

// titleFor keys the document title off the invoice status: a paid invoice is a RECEIPT, everything else
// an INVOICE.
func (d InvoiceData) titleFor() string {
	if d.Status == "paid" {
		return "RECEIPT"
	}
	return "INVOICE"
}

// statusChip returns the chip label + colors for the status, mirroring the email pill palette
// (positive / info / warning).
func (d InvoiceData) statusChip() (label string, fg, bg *props.Color) {
	switch d.Status {
	case "paid":
		return "PAID", &props.Color{Red: 17, Green: 99, Blue: 47}, &props.Color{Red: 236, Green: 247, Blue: 240}
	case "failed":
		return "FAILED", &props.Color{Red: 138, Green: 60, Blue: 7}, &props.Color{Red: 254, Green: 246, Blue: 231}
	default:
		return "DUE", brand, &props.Color{Red: 238, Green: 242, Blue: 251}
	}
}

// BuildInvoice renders a subscription invoice/receipt PDF and returns its bytes.
func BuildInvoice(d InvoiceData) ([]byte, error) {
	m := maroto.New(config.NewBuilder().
		WithLeftMargin(16).WithRightMargin(16).WithTopMargin(16).WithBottomMargin(16).
		WithAuthor("Servd", false).WithCreator("Servd", false).
		WithTitle(d.titleFor()+" "+d.Number, false).
		WithPageNumber(props.PageNumber{
			Pattern: "Servd · support@getservd.io",
			Place:   props.Bottom, Size: 8, Color: muted,
		}).
		Build())

	// --- header: wordmark + title + status chip -------------------------------------------------
	label, chipFg, chipBg := d.statusChip()
	m.AddRow(6, text.NewCol(12, "SERVD", props.Text{Size: 10, Style: fontstyle.Bold, Color: brand}))
	m.AddRow(12,
		text.NewCol(8, d.titleFor(), props.Text{Size: 22, Style: fontstyle.Bold, Color: ink, Top: 1}),
		col.New(4).Add(text.New(label, props.Text{
			Size: 9, Style: fontstyle.Bold, Color: chipFg, Align: align.Center, Top: 3,
		})).WithStyle(&props.Cell{BackgroundColor: chipBg}),
	)
	m.AddRow(6, text.NewCol(12, d.Number+" · Issued "+d.IssuedAt.Format("2 Jan 2006"),
		props.Text{Size: 9, Color: muted}))
	addRule(m)

	// --- bill from / bill to --------------------------------------------------------------------
	m.AddRow(5)
	m.AddRow(5,
		text.NewCol(6, "FROM", props.Text{Size: 7, Style: fontstyle.Bold, Color: muted}),
		text.NewCol(6, "BILL TO", props.Text{Size: 7, Style: fontstyle.Bold, Color: muted}),
	)
	m.AddRow(5,
		text.NewCol(6, "Servd", props.Text{Size: 10, Style: fontstyle.Bold, Color: ink}),
		text.NewCol(6, d.BusinessName, props.Text{Size: 10, Style: fontstyle.Bold, Color: ink}),
	)
	m.AddRow(5,
		text.NewCol(6, "support@getservd.io", props.Text{Size: 9, Color: muted}),
		text.NewCol(6, fallbackStr(d.BillingEmail, "—"), props.Text{Size: 9, Color: muted}),
	)

	// --- charge line table ----------------------------------------------------------------------
	m.AddRow(8)
	desc := d.PlanName
	if d.PeriodLabel != "" {
		desc += " · " + d.PeriodLabel
	}
	addTable(m, Table{
		Columns: []string{"Description", "Amount"},
		Aligns:  []bool{false, true},
		Rows: []Row{
			{Cells: []string{desc, d.Subtotal}},
		},
	})

	// --- summary: subtotal / VAT / total --------------------------------------------------------
	summaryLine(m, "Subtotal", d.Subtotal, false)
	if d.VatAmount != "" {
		summaryLine(m, fallbackStr(d.VatLabel, "VAT"), d.VatAmount, false)
	}
	m.AddRow(2, col.New(12).Add(text.New("", props.Text{})).WithStyle(&props.Cell{
		BorderColor: hairline, BorderType: border.Top, LineStyle: linestyle.Solid,
	}))
	summaryLine(m, "Total", d.Total, true)

	// --- payment details ------------------------------------------------------------------------
	if d.Method != "" || d.PaymentRef != "" || d.PaidAt != nil {
		m.AddRow(10)
		addRule(m)
		m.AddRow(6, text.NewCol(12, "PAYMENT", props.Text{Size: 7, Style: fontstyle.Bold, Color: muted, Top: 2}))
		if d.PaidAt != nil {
			detailLine(m, "Paid on", d.PaidAt.Format("2 Jan 2006, 3:04 PM"))
		}
		if d.Method != "" {
			detailLine(m, "Method", d.Method)
		}
		if d.PaymentRef != "" {
			detailLine(m, "Reference", d.PaymentRef)
		}
	}
	if d.NextRenewal != "" {
		detailLine(m, "Next renewal", d.NextRenewal)
	}

	// --- footer note ----------------------------------------------------------------------------
	m.AddRow(14)
	m.AddRow(6, text.NewCol(12,
		"Thank you for using Servd. Questions about this invoice? Reply to any Servd email or contact support@getservd.io.",
		props.Text{Size: 8, Color: muted, Align: align.Left}))

	doc, err := m.Generate()
	if err != nil {
		return nil, fmt.Errorf("pdf invoice generate: %w", err)
	}
	return doc.GetBytes(), nil
}

// summaryLine renders a right-aligned "label … value" summary row; bold for the total.
func summaryLine(m core.Maroto, label, value string, strong bool) {
	style := fontstyle.Normal
	size := 10.0
	color := ink
	if strong {
		style = fontstyle.Bold
		size = 13
	} else {
		color = muted
	}
	m.AddRow(7,
		text.NewCol(8, label, props.Text{Size: size, Style: style, Color: color, Align: align.Right, Top: 1}),
		text.NewCol(4, value, props.Text{Size: size, Style: fontstyle.Bold, Color: ink, Align: align.Right, Top: 1}),
	)
}

// detailLine renders a "Label   Value" row for the payment block.
func detailLine(m core.Maroto, label, value string) {
	m.AddRow(6,
		text.NewCol(4, label, props.Text{Size: 9, Color: muted, Top: 1}),
		text.NewCol(8, value, props.Text{Size: 9, Color: ink, Top: 1}),
	)
}

func fallbackStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
