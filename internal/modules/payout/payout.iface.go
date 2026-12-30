package payout

import (
	"context"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Repository is the Postgres seam. The execution path (flip to processing + available→payout ledger
// post) runs inside one Tx so money and payout state never diverge.
type Repository interface {
	Tx(ctx context.Context, fn func(TxRepository) error) error

	CreateAccount(ctx context.Context, p db.CreatePayoutAccountParams) (db.PayoutAccount, error)
	GetAccount(ctx context.Context, businessID, id uuid.UUID) (db.PayoutAccount, bool, error)
	ListAccounts(ctx context.Context, businessID uuid.UUID) ([]db.PayoutAccount, error)
	// OwnerEmail is the signed-in user's email — where the add-account confirmation code is sent.
	OwnerEmail(ctx context.Context, businessID, userID uuid.UUID) (string, bool, error)
	ClearDefaults(ctx context.Context, businessID uuid.UUID) error
	SetDefault(ctx context.Context, businessID, id uuid.UUID) (db.PayoutAccount, error)

	// Payout PIN (C-08): one hashed 4-digit PIN per business.
	GetPin(ctx context.Context, businessID uuid.UUID) (db.PayoutPin, bool, error)
	UpsertPin(ctx context.Context, businessID uuid.UUID, hash string) (db.PayoutPin, error)

	CreatePayout(ctx context.Context, p db.CreatePayoutParams) (db.Payout, error)
	GetPayout(ctx context.Context, businessID, id uuid.UUID) (db.Payout, bool, error)
	Approve(ctx context.Context, businessID, id, approvedBy uuid.UUID) (db.Payout, bool, error)
	Reject(ctx context.Context, businessID, id, approvedBy uuid.UUID, reason string) (db.Payout, bool, error)
	Requeue(ctx context.Context, businessID, id uuid.UUID) (db.Payout, bool, error) // admin re-queue of a failed payout
	ListPayouts(ctx context.Context, businessID uuid.UUID, limit int32) ([]db.Payout, error)
	// UserNames resolves display names for the "Requested by" column.
	UserNames(ctx context.Context, businessID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]string, error)
	// ManagersCanRequest reads the business's "Managers can request payouts" preference (default on).
	ManagersCanRequest(ctx context.Context, businessID uuid.UUID) (bool, error)

	ListApproved(ctx context.Context, limit int32) ([]db.Payout, error)   // worker: ready to execute
	ListProcessing(ctx context.Context, limit int32) ([]db.Payout, error) // worker: verify-before-retry
	SetProviderRef(ctx context.Context, id uuid.UUID, providerRef string) error
	MarkCompleted(ctx context.Context, id uuid.UUID, providerRef, receipt *string) (db.Payout, error)
	MarkFailed(ctx context.Context, id uuid.UUID, reason string) (db.Payout, error)
}

// TxRepository is the subset usable inside Tx; it exposes the live pgx.Tx so the available→payout
// ledger post shares the same transaction as the status flip + outbox enqueue.
type TxRepository interface {
	Tx() pgx.Tx
	// LockBusinessLedger takes a tx-scoped advisory lock keyed on the business, serialising concurrent
	// payout holds for that business so a solvency check and the debit it guards share one snapshot
	// (BUG-06). Released at tx end.
	LockBusinessLedger(ctx context.Context, businessID uuid.UUID) error
	// AvailableInTx reads the business's spendable (available) balance WITHIN this tx, so the value
	// reflects any hold a prior-committed sibling tx already posted. Returns positive minor units.
	AvailableInTx(ctx context.Context, businessID uuid.UUID, cur money.Currency) (money.Money, error)
	// FailApprovedInTx flips an approved payout to failed within this tx (no ledger post), used by the
	// solvency check when the hold would overdraw. ok=false means it was no longer approved.
	FailApprovedInTx(ctx context.Context, id uuid.UUID, reason string) (ok bool, err error)
	MarkProcessing(ctx context.Context, id uuid.UUID, providerRef *string) (db.Payout, bool, error)
	Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error
}

// Provider gives the active PaymentProvider (global selection) for name-enquiry + transfer.
type Provider interface {
	Payment(ctx context.Context) (providers.PaymentProvider, error)
}

// Balances reads the business's available-to-pay-out balance from the wallet ledger (RFC §6d.iv) and
// lists the businesses with automatic payouts enabled (sprint 015 §8). The wallet.Reader satisfies it.
type Balances interface {
	Available(ctx context.Context, businessID uuid.UUID, cur money.Currency) (money.Money, error)
	ListAutoPayouts(ctx context.Context, cur money.Currency) ([]wallet.AutoPayoutCandidate, error)
	// MarkAutoPayoutRan stamps the Lagos day an automatic payout was created for (once-per-period guard).
	MarkAutoPayoutRan(ctx context.Context, walletID uuid.UUID, period string) error
	// AutoPayoutMin is the business's minimum payout in minor units (0 = none); applies to manual + automatic.
	AutoPayoutMin(ctx context.Context, businessID uuid.UUID, cur money.Currency) (int64, error)
}

// Banks lists the supported NGN banks for the name-enquiry UI (GET /ref/banks).
type Banks interface {
	List(ctx context.Context) []providers.Bank
}

// Service is the worker-facing seam: the payout executor the scheduler ticks, plus the admin
// re-queue action (RFC §7d.iii) that money-ops drives through the composition root.
type Service interface {
	// RunApproved executes every approved payout (RFC §6h). Called on a ticker by cmd/worker.
	RunApproved(ctx context.Context, batch int32) (int, error)
	// VerifyProcessing re-checks provider state for processing payouts (verify-before-retry).
	VerifyProcessing(ctx context.Context, batch int32) (int, error)
	// RunAutoPayouts creates (and auto-approves) a payout for every business with automatic payouts
	// enabled whose available balance clears its minimum (sprint 015 §8). Called on a daily tick by the
	// worker; the created payouts flow through the SAME approve→execute path as manual ones.
	RunAutoPayouts(ctx context.Context, batch int32) (int, error)
	// RequeuePayout flips a FAILED payout back to approved so the worker re-executes it. Returns an
	// error (not a ServiceResult) because the caller is the admin module, not an HTTP controller.
	RequeuePayout(ctx context.Context, businessID, id uuid.UUID) error
}

// controllerService is the owner-facing surface.
type controllerService interface {
	// Adding an account is two steps (step 1 re-validates + emails a code; step 2 confirms it).
	StartAddAccount(ctx context.Context, businessID, userID uuid.UUID, req AddAccountReq) httpx.ServiceResult[AddAccountChallengeView]
	ConfirmAddAccount(ctx context.Context, businessID, userID uuid.UUID, req ConfirmAccountReq) httpx.ServiceResult[AccountView]
	ResendAddAccountOTP(ctx context.Context, businessID, userID uuid.UUID, req ResendAccountReq) httpx.ServiceResult[AddAccountChallengeView]
	ListAccounts(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]AccountView]
	SetDefaultAccount(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[AccountView]
	Resolve(ctx context.Context, req ResolveReq) httpx.ServiceResult[NameView]
	Banks(ctx context.Context) httpx.ServiceResult[[]BankView]
	Balance(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BalanceView]
	PinStatus(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[PinView]
	SetPin(ctx context.Context, businessID uuid.UUID, req SetPinReq) httpx.ServiceResult[PinView]
	VerifyPin(ctx context.Context, businessID, userID, sessionID uuid.UUID, req VerifyPinReq) httpx.ServiceResult[PinRefView]

	Request(ctx context.Context, businessID uuid.UUID, req RequestReq) httpx.ServiceResult[PayoutView]
	ApprovePayout(ctx context.Context, businessID, id, approvedBy uuid.UUID) httpx.ServiceResult[PayoutView]
	RejectPayout(ctx context.Context, businessID, id, approvedBy uuid.UUID, req RejectReq) httpx.ServiceResult[PayoutView]
	ListPayouts(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]PayoutView]
	GetPayout(ctx context.Context, businessID, id uuid.UUID) httpx.ServiceResult[PayoutView]
	// RequestAsManager is a staff member's payout REQUEST (never auto-approved; an owner approves with their PIN).
	RequestAsManager(ctx context.Context, businessID uuid.UUID, req RequestReq) httpx.ServiceResult[PayoutView]
}
