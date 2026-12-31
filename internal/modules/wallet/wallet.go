// Package wallet is the Servd money primitive (sprint 015): one place money lives and moves across
// the whole platform. It OWNS the generalised double-entry engine (folded from platform/ledger): a
// wallet is an addressable store of value with an owner (platform | business | …), a kind, a type, a
// scheme and limits, plus a 10-digit servd_account_number. Every money event is a BALANCED journal
// between wallets — its lines sum to exactly zero, written with an idempotency key and a typed kind.
// A single journal may span wallets of DIFFERENT owners (a sale credits a business AND Servd at once).
//
// The invariants carried verbatim from the old ledger (and asserted before any write): ≥2 lines, one
// currency, positive amounts, debits == credits; idempotent on the journal key; balances are
// SUM-over-lines, never stored; posts run in the caller's tx so the journal commits with the state
// change it accompanies; a per-wallet advisory lock serialises holds so a debit can never overdraw.
package wallet

import (
	"errors"
	"fmt"

	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// Owner types (wallets.owner_type CHECK). 'branch' is accepted for the future but v1 posts none.
const (
	OwnerPlatform = "platform"
	OwnerBusiness = "business"
	OwnerBranch   = "branch"
	OwnerPartner  = "partner" // referral partner's earnings wallet (sprint 019 F2)
)

// Wallet kinds (sprint 015 §5c). A text column + this registry — adding a kind is code, not a
// migration. Business kinds hold the restaurant's money; platform kinds hold Servd's.
const (
	// business
	KindAvailable = "available" // withdrawable (settlement)
	KindPending   = "pending"   // card funds still clearing ("In settlement")
	KindCash      = "cash"      // staff-recorded cash drawer
	// platform (Servd)
	KindFeeRevenue          = "fee_revenue"          // our commission income
	KindTaxHeld             = "tax_held"             // VAT float for FIRS
	KindSubscriptionRevenue = "subscription_revenue" // SaaS income
	KindProviderClearing    = "provider_clearing"    // money the PSP holds before releasing to us
	KindPayoutClearing      = "payout_clearing"      // in-flight payouts to restaurant banks
	KindPlatformFunding     = "platform_funding"     // the named source every admin top-up draws from
	KindExternal            = "external"             // the outside world (payer cards, destination banks)
)

// Wallet types (wallets.type CHECK) — the behavioural class that drives scheme defaults + reporting.
const (
	TypeSettlement = "settlement"
	TypeIncome     = "income"
	TypeLiability  = "liability"
	TypeClearing   = "clearing"
	TypeCash       = "cash"
	TypeExternal   = "external"
)

// Journal kinds (journals.kind CHECK).
const (
	JKindOrderCapture       = "order_capture"
	JKindRefund             = "refund"
	JKindPayout             = "payout"
	JKindSubscriptionCharge = "subscription_charge"
	JKindFee                = "fee"
	JKindReversal           = "reversal"
	JKindCash               = "cash"
	JKindAdjustment         = "adjustment"
	JKindSettlement         = "settlement"
	JKindTopup              = "topup"
)

const (
	dirDebit  = "debit"
	dirCredit = "credit"
)

var (
	// ErrUnbalanced — a spec's debits ≠ credits (rejected before any write).
	ErrUnbalanced = errors.New("wallet: journal is not balanced")
	// ErrNoLines — fewer than two lines (a post needs at least a debit and a credit).
	ErrNoLines = errors.New("wallet: a journal needs at least two lines")
	// ErrCurrencyMix — lines carried more than one currency.
	ErrCurrencyMix = errors.New("wallet: a journal cannot mix currencies")
	// ErrOverdraw — a debit would drive a non-external, non-allow_negative wallet below zero.
	ErrOverdraw = errors.New("wallet: debit would overdraw the wallet")
	// ErrWalletFrozen — a line targets a frozen wallet.
	ErrWalletFrozen = errors.New("wallet: wallet is frozen")
	// ErrUnknownWallet — a line named an (owner, kind) with no wallet and Ensure was not asked for.
	ErrUnknownWallet = errors.New("wallet: no wallet for the named owner+kind")
)

// Owner identifies who a wallet belongs to. For a platform singleton, ID is uuid.Nil.
type Owner struct {
	Type string
	ID   uuid.UUID // uuid.Nil for a platform singleton
}

// Platform is the platform (Servd) owner — a singleton, no id.
func Platform() Owner { return Owner{Type: OwnerPlatform, ID: uuid.Nil} }

// Business is a business owner.
func Business(id uuid.UUID) Owner { return Owner{Type: OwnerBusiness, ID: id} }

// Partner is a referral partner owner (their earnings wallet). Sprint 019 F2.
func Partner(id uuid.UUID) Owner { return Owner{Type: OwnerPartner, ID: id} }

// IsPlatform reports whether this is the platform singleton.
func (o Owner) IsPlatform() bool { return o.Type == OwnerPlatform }

// Entry is one line of a post: move Amount on a wallet, in Direction. The wallet is named by (Owner,
// Kind) and auto-ensured at post time (minting it + its account number on first use), so a caller
// never pre-creates Servd's fee_revenue wallet — the first sale does.
type Entry struct {
	Owner     Owner
	Kind      string
	Direction string // dirDebit | dirCredit
	Amount    money.Money
}

// Debit / Credit build entries. Debits grow receivable-like sources (external, cash); credits grow
// available/fee_revenue/tax_held — the caller composes a balanced set.
func Debit(owner Owner, kind string, amt money.Money) Entry {
	return Entry{Owner: owner, Kind: kind, Direction: dirDebit, Amount: amt}
}
func Credit(owner Owner, kind string, amt money.Money) Entry {
	return Entry{Owner: owner, Kind: kind, Direction: dirCredit, Amount: amt}
}

// Spec is one balanced post. BusinessID is the tenant the journal concerns (for scoped reads); it is
// the zero UUID for a platform-only post (e.g. settling provider_clearing), which stores NULL.
type Spec struct {
	BusinessID     uuid.UUID // uuid.Nil ⇒ platform-only journal (business_id NULL)
	Kind           string
	IdempotencyKey string
	Memo           string
	OrderID        *uuid.UUID
	PaymentID      *uuid.UUID
	Lines          []Entry
}

// Posted is the result of a post (or an idempotent replay).
type Posted struct {
	JournalID uuid.UUID
	Replayed  bool
}

// assertBalanced enforces the invariant before any row is written: ≥2 lines, one currency, positive
// amounts, debits == credits. Identical to the old ledger's rule — the wallet model does not weaken it.
func assertBalanced(spec Spec) error {
	if len(spec.Lines) < 2 {
		return ErrNoLines
	}
	cur := spec.Lines[0].Amount.Currency()
	var debit, credit int64
	for _, e := range spec.Lines {
		if e.Amount.Currency() != cur {
			return ErrCurrencyMix
		}
		if e.Amount.Amount() <= 0 {
			return fmt.Errorf("wallet: line amount must be positive, got %d", e.Amount.Amount())
		}
		switch e.Direction {
		case dirDebit:
			debit += e.Amount.Amount()
		case dirCredit:
			credit += e.Amount.Amount()
		default:
			return fmt.Errorf("wallet: bad direction %q", e.Direction)
		}
	}
	if debit != credit {
		return fmt.Errorf("%w: debits %d != credits %d", ErrUnbalanced, debit, credit)
	}
	return nil
}

// bandFor returns the account-number band digit for an owner+kind (sprint 015 §6): 1 business
// available, 2 business pending, 9 platform (any), 0 anything else. The band is for human tracing
// only — logic reads owner_type/kind, never the band.
func bandFor(ownerType, kind string) string {
	switch {
	case ownerType == OwnerPlatform:
		return "9"
	case ownerType == OwnerBusiness && kind == KindAvailable:
		return "1"
	case ownerType == OwnerBusiness && kind == KindPending:
		return "2"
	case ownerType == OwnerBranch && kind == KindAvailable:
		return "3"
	case ownerType == OwnerBranch && kind == KindPending:
		return "4"
	default:
		return "0"
	}
}

// typeForKind returns the behavioural type a freshly-ensured wallet of a kind gets. Only the kinds a
// caller can auto-ensure at post time need to be here; platform kinds are all seeded by migration.
func typeForKind(kind string) string {
	switch kind {
	case KindAvailable, KindPending:
		return TypeSettlement
	case KindCash:
		return TypeCash
	case KindFeeRevenue, KindSubscriptionRevenue, KindPlatformFunding:
		return TypeIncome
	case KindTaxHeld:
		return TypeLiability
	case KindProviderClearing, KindPayoutClearing:
		return TypeClearing
	case KindExternal:
		return TypeExternal
	default:
		return TypeSettlement
	}
}
