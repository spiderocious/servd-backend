//go:build integration

// Sprint 016 — the refund charge_ref path on real Postgres. Proves: a provider that surfaces a second
// identifier (ChargeID, the "ch_..." refund key) has it captured into payments.charge_ref on both the
// webhook and the poll-first settle path; and a Bachs-active platform refuses to refund a payment whose
// charge_ref hasn't been captured yet (the guard that stops sending the wrong id), cleanly, before any
// journal is posted.
package payment

import (
	"context"
	"encoding/json"
	"testing"

	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

// bachsNamedProvider wraps the mock but reports Name()=="bachs", so the charge_ref guard (which keys on
// the provider name) engages exactly as it would in production with Bachs active.
type bachsNamedProvider struct{ *providers.MockPayment }

func (bachsNamedProvider) Name() string { return "bachs" }

func TestIntegration_ChargeRef_CapturedOnWebhook(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h)
	ctx := context.Background()

	init := svc.InitiateCharge(ctx, s.biz, InitiateChargeReq{OrderID: s.order.String(), Email: "g@pay.test", Method: MethodCard})
	if !init.IsOk() {
		t.Fatalf("initiate: %s", init.Failure().Code.Identity)
	}
	payRef := init.Value().Ref

	// a charge.success webhook nudges the poll-first reconcile. Per the house rule the system does NOT
	// trust the webhook body — it re-verifies via VerifyCharge and captures charge_ref from THAT (the
	// mock's verify surfaces ChargeID = "mockch_<providerRef>"). So charge_ref ends up verify-sourced,
	// not webhook-body-sourced — which is exactly the trust model we want.
	body, _ := json.Marshal(map[string]any{
		"kind": "charge.success", "reference": payRef, "providerId": "mock_" + payRef,
		"chargeId": "ch_webhook_1", "amountMinor": s.total, "currency": "NGN",
	})
	if r := svc.HandleWebhook(ctx, "mock", body, nil); !r.IsOk() {
		t.Fatalf("webhook: %s", r.Failure().Code.Identity)
	}
	var chargeRef string
	h.Pool.QueryRow(ctx, `SELECT COALESCE(charge_ref,'') FROM payments WHERE ref=$1`, payRef).Scan(&chargeRef)
	if chargeRef != "mockch_mock_"+payRef {
		t.Fatalf("charge_ref = %q, want the verify-sourced mockch_mock_%s", chargeRef, payRef)
	}
}

func TestIntegration_ChargeRef_CapturedOnPollFirstReconcile(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc, mock := liveServiceWithMock(h)
	ctx := context.Background()
	// the mock's VerifyCharge surfaces a ChargeID ("mockch_<ref>") on success; the reconcile path must
	// capture it even with NO webhook ever arriving.
	mock.Script(providers.OutcomeSuccess)

	init := svc.InitiateCharge(ctx, s.biz, InitiateChargeReq{OrderID: s.order.String(), Email: "g@pay.test", Method: MethodCard})
	if !init.IsOk() {
		t.Fatalf("initiate: %s", init.Failure().Code.Identity)
	}
	payRef := init.Value().Ref
	paymentID, _ := uuid.Parse(init.Value().ID)

	// drive the on-demand verify (poll-first), which settles + should capture charge_ref
	if r := svc.VerifyNow(ctx, s.biz, paymentID); !r.IsOk() {
		t.Fatalf("verify: %s", r.Failure().Code.Identity)
	}
	var status, chargeRef string
	h.Pool.QueryRow(ctx, `SELECT status, COALESCE(charge_ref,'') FROM payments WHERE ref=$1`, payRef).Scan(&status, &chargeRef)
	if status != StatusSuccessful {
		t.Fatalf("status=%s want successful", status)
	}
	// VerifyCharge is called with the stored provider_ref ("mock_<payRef>"), and the mock's ChargeID is
	// "mockch_<thatRef>" — so the poll path captures charge_ref with NO webhook ever arriving.
	if chargeRef != "mockch_mock_"+payRef {
		t.Fatalf("charge_ref=%q, want mockch_mock_%s (captured on the poll path, no webhook)", chargeRef, payRef)
	}
}

func TestIntegration_Refund_BachsGuard_FailsWhenChargeRefMissing(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	ctx := context.Background()
	// a Bachs-active platform, with a mock that scripts a successful charge but we will NOT let the
	// charge_ref be captured (we settle via cash so no charge_ref ever lands).
	mock := providers.NewMockPayment(testLog)
	mock.Script(providers.OutcomeSuccess)
	svc := NewService(NewRepo(h.Pool), staticProvider{p: bachsNamedProvider{mock}}, liveOrders{h: h}, liveGuestOrders{}, noopRaw{}, testLog)

	// a cash payment is successful + refundable but has NO provider charge_ref.
	cash := svc.RecordCash(ctx, s.biz, RecordCashReq{OrderID: s.order.String()})
	if !cash.IsOk() {
		t.Fatalf("cash: %s", cash.Failure().Code.Identity)
	}
	paymentID, _ := uuid.Parse(cash.Value().ID)

	// refunding under Bachs with no charge_ref must fail cleanly — and post NO refund journal.
	before := refundJournalCount(t, h)
	res := svc.Refund(ctx, s.biz, RefundReq{PaymentID: paymentID.String()})
	if res.IsOk() {
		t.Fatal("refund must fail when charge_ref is missing under Bachs")
	}
	if res.Failure().Code.Identity != CodeRefundChargeRefMissing.Identity {
		t.Fatalf("code=%s want %s", res.Failure().Code.Identity, CodeRefundChargeRefMissing.Identity)
	}
	if after := refundJournalCount(t, h); after != before {
		t.Fatalf("a guarded refund must post NO journal: before=%d after=%d", before, after)
	}
	_ = money.NGN
}

func refundJournalCount(t *testing.T, h *testinfra.Harness) int {
	t.Helper()
	var n int
	h.Pool.QueryRow(context.Background(), `SELECT count(*) FROM journals WHERE kind='refund'`).Scan(&n)
	return n
}
