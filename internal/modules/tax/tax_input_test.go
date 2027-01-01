package tax

import (
	"encoding/json"
	"testing"
)

// An edit that leaves out "active"/"showOnReceipt" must be recognisable as "not provided", so the service keeps the stored
// values instead of pausing the tax.
func TestRuleInputRecordsWhichBooleansWereSent(t *testing.T) {
	var a RuleInput
	if err := json.Unmarshal([]byte(`{"name":"VAT","rateBps":500,"calc":"percent","type":"on_top","appliesTo":"all"}`), &a); err != nil {
		t.Fatal(err)
	}
	if a.ActiveSet || a.ShowOnReceiptSet {
		t.Fatalf("absent keys must not count as sent: %+v", a)
	}
	var b RuleInput
	if err := json.Unmarshal([]byte(`{"name":"VAT","active":false,"showOnReceipt":true}`), &b); err != nil {
		t.Fatal(err)
	}
	if !b.ActiveSet || b.Active || !b.ShowOnReceiptSet || !b.ShowOnReceipt {
		t.Fatalf("explicit values must be kept: %+v", b)
	}
}
