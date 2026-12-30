//go:build integration

// Sprint 016 — the payout destination id round-trips from the account row into the provider Transfer
// call, against a live Postgres. A recording provider captures the TransferReq so we can assert the
// executeOne path reads payout_accounts.provider_destination_id and passes it through (empty for the
// raw-detail providers, a pd_... for Bachs).
package payout

import (
	"context"
	"sync"
	"testing"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

// recordingProvider embeds the mock (success-scripted by the caller) and records the last TransferReq.
type recordingProvider struct {
	*providers.MockPayment
	mu   sync.Mutex
	last providers.TransferReq
}

func (r *recordingProvider) Transfer(ctx context.Context, req providers.TransferReq) (providers.TransferResult, error) {
	r.mu.Lock()
	r.last = req
	r.mu.Unlock()
	return r.MockPayment.Transfer(ctx, req)
}

func TestIntegration_Payout_PassesProviderDestinationID(t *testing.T) {
	h := testinfra.New(t)
	ctx := context.Background()
	biz := seedBusiness(t, h)
	seedAvailable(t, h, biz, 1_000_000)
	approver := seedUser(t, h, biz)

	rec := &recordingProvider{MockPayment: providers.NewMockPayment(testLog)}
	rec.Script(providers.OutcomeSuccess)
	svc := NewService(NewRepo(h.Pool), staticProvider{p: rec}, wallet.NewReader(h.Pool), StaticBanks{}, testLog)

	// seed an account WITH a destination id, as the Bachs add-flow would persist.
	destID := "pd_integration_1"
	acc, err := svc.repo.CreateAccount(ctx, db.CreatePayoutAccountParams{
		BusinessID: biz, BankCode: "058", AccountNumber: "0123456789", AccountName: "TEST ACCOUNT",
		Verified: true, IsDefault: true, ProviderDestinationID: &destID,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}

	req := svc.Request(ctx, biz, RequestReq{AccountID: acc.ID.String(), AmountMinor: 400_000})
	if !req.IsOk() {
		t.Fatalf("request: %s", req.Failure().Code.Identity)
	}
	id := uuid.MustParse(req.Value().ID)
	if ap := svc.ApprovePayout(ctx, biz, id, approver); !ap.IsOk() {
		t.Fatalf("approve: %s", ap.Failure().Code.Identity)
	}
	if n, err := svc.RunApproved(ctx, 50); err != nil || n != 1 {
		t.Fatalf("run approved: n=%d err=%v", n, err)
	}

	rec.mu.Lock()
	got := rec.last.ProviderDestinationID
	rec.mu.Unlock()
	if got != destID {
		t.Fatalf("Transfer received ProviderDestinationID=%q, want %q", got, destID)
	}
	_ = money.NGN
}
