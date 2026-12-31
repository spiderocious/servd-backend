package pdf

import (
	"bytes"
	"testing"
	"time"
)

// TestBuildInvoice_PaidReceipt renders a paid receipt and asserts it produces a non-trivial PDF.
func TestBuildInvoice_PaidReceipt(t *testing.T) {
	paid := time.Date(2027, 1, 3, 9, 30, 0, 0, time.UTC)
	doc, err := BuildInvoice(InvoiceData{
		Number:       "SRV-A1B2C3D4",
		Status:       "paid",
		IssuedAt:     paid,
		PaidAt:       &paid,
		BusinessName: "Ofada House",
		BillingEmail: "billing@ofadahouse.ng",
		PlanName:     "Growth — Monthly",
		PeriodLabel:  "3 Jan – 2 Feb 2027",
		Subtotal:     "NGN 23,256",
		VatLabel:     "VAT (7.5%)",
		VatAmount:    "NGN 1,744",
		Total:        "NGN 25,000",
		Method:       "Card ending 4417",
		PaymentRef:   "PSH_12345",
		NextRenewal:  "3 February 2027",
	})
	if err != nil {
		t.Fatalf("BuildInvoice: %v", err)
	}
	if len(doc) < 1000 {
		t.Fatalf("PDF suspiciously small: %d bytes", len(doc))
	}
	if !bytes.HasPrefix(doc, []byte("%PDF-")) {
		t.Fatalf("output is not a PDF (prefix %q)", doc[:min(5, len(doc))])
	}
}

// TestBuildInvoice_OpenInvoice renders an unpaid invoice (no payment block).
func TestBuildInvoice_OpenInvoice(t *testing.T) {
	doc, err := BuildInvoice(InvoiceData{
		Number:       "SRV-OPEN0001",
		Status:       "open",
		IssuedAt:     time.Now().UTC(),
		BusinessName: "Suya Spot",
		PlanName:     "Starter — Monthly",
		PeriodLabel:  "1 – 31 Jan 2027",
		Subtotal:     "NGN 9,302",
		VatLabel:     "VAT (7.5%)",
		VatAmount:    "NGN 698",
		Total:        "NGN 10,000",
	})
	if err != nil {
		t.Fatalf("BuildInvoice open: %v", err)
	}
	if !bytes.HasPrefix(doc, []byte("%PDF-")) {
		t.Fatalf("output is not a PDF")
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
