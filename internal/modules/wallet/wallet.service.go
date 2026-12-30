package wallet

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Service is the HTTP-facing surface of the wallet module (sprint 015 §9/§10): the admin money console
// (platform overview, wallet-by-account-number + journal, top-up, freeze) and the owner Finance read
// (your wallets). The posting engine + Reader are the seams the money modules use; this is the
// read/admin layer on top.
type Service interface {
	PlatformOverview(ctx context.Context) httpx.ServiceResult[PlatformOverview]
	WalletDetail(ctx context.Context, accountNo string, feedLimit int32) httpx.ServiceResult[WalletDetailView]
	TopUp(ctx context.Context, req TopUpReq) httpx.ServiceResult[WalletView]
	SetFrozen(ctx context.Context, accountNo string, frozen bool) httpx.ServiceResult[WalletView]
	OwnerWallets(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[OwnerWalletsView]
	OwnerAutoPayout(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[AutoPayoutView]
	SetOwnerAutoPayout(ctx context.Context, businessID uuid.UUID, req SetAutoPayoutReq) httpx.ServiceResult[AutoPayoutView]
}

type service struct {
	pool   *pgxpool.Pool
	reader *Reader
	engine *Engine
	cur    money.Currency
	log    *slog.Logger
	nowFn  func() time.Time
}

// NewService builds the wallet HTTP service over a pool.
func NewService(pool *pgxpool.Pool, cur money.Currency, log *slog.Logger) *service {
	if cur == "" {
		cur = money.NGN
	}
	return &service{pool: pool, reader: NewReader(pool), engine: NewEngine(), cur: cur, log: log, nowFn: time.Now}
}

func (s *service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// PlatformOverview returns all of Servd's own wallets with balances (admin money dashboard, §9a).
func (s *service) PlatformOverview(ctx context.Context) httpx.ServiceResult[PlatformOverview] {
	rows, err := s.reader.ListPlatform(ctx, s.cur)
	if err != nil {
		return persist[PlatformOverview]("list platform wallets", err)
	}
	out := PlatformOverview{Wallets: make([]WalletView, 0, len(rows))}
	for _, ow := range rows {
		out.Wallets = append(out.Wallets, toWalletView(ow.Wallet, ow.Spendable))
	}
	return httpx.Ok(out, CodePlatformOverview)
}

// WalletDetail resolves a wallet by its account number and returns it + its recent movement feed (§9b).
func (s *service) WalletDetail(ctx context.Context, accountNo string, feedLimit int32) httpx.ServiceResult[WalletDetailView] {
	accountNo = strings.TrimSpace(accountNo)
	if !Verify(accountNo) {
		return fail[WalletDetailView](CodeBadAccountNo)
	}
	w, err := db.New(s.pool).GetWalletByAccountNo(ctx, accountNo)
	if errors.Is(err, pgx.ErrNoRows) {
		return fail[WalletDetailView](CodeWalletNotFound)
	}
	if err != nil {
		return persist[WalletDetailView]("get wallet", err)
	}
	bal, err := s.reader.Balance(ctx, w.ID, s.cur)
	if err != nil {
		return persist[WalletDetailView]("wallet balance", err)
	}
	if feedLimit <= 0 || feedLimit > 200 {
		feedLimit = 50
	}
	feedRows, err := db.New(s.pool).ListWalletJournalFeed(ctx, db.ListWalletJournalFeedParams{
		WalletID: w.ID, RowLimit: feedLimit,
	})
	if err != nil {
		return persist[WalletDetailView]("wallet feed", err)
	}
	feed := make([]FeedEntry, 0, len(feedRows))
	for _, r := range feedRows {
		e := FeedEntry{
			LineID: r.LineID.String(), JournalID: r.JournalID.String(), JournalKind: r.JournalKind,
			Direction: r.Direction, Amount: money.New(r.AmountMinor, s.cur), Memo: r.Memo,
			CreatedAt: iso(r.CreatedAt),
		}
		if r.OrderID.Valid {
			oid := uuid.UUID(r.OrderID.Bytes).String()
			e.OrderID = &oid
		}
		if r.PaymentID.Valid {
			pid := uuid.UUID(r.PaymentID.Bytes).String()
			e.PaymentID = &pid
		}
		feed = append(feed, e)
	}
	return httpx.Ok(WalletDetailView{Wallet: toWalletView(w, bal), Feed: feed}, CodeWalletDetail)
}

// TopUp funds a target wallet (by account number) from the named platform_funding wallet — a balanced,
// audited adjustment (sprint 015 §9c). Money never appears from nowhere: it moves platform_funding →
// target. The target is resolved by account number; the post addresses it by its real owner+kind.
func (s *service) TopUp(ctx context.Context, req TopUpReq) httpx.ServiceResult[WalletView] {
	accountNo := strings.TrimSpace(req.AccountNo)
	if !Verify(accountNo) {
		return fail[WalletView](CodeBadAccountNo)
	}
	if req.AmountMinor <= 0 {
		return failFields[WalletView](CodeBadAmount, map[string]string{"amountMinor": "must be positive"})
	}
	w, err := db.New(s.pool).GetWalletByAccountNo(ctx, accountNo)
	if errors.Is(err, pgx.ErrNoRows) {
		return fail[WalletView](CodeWalletNotFound)
	}
	if err != nil {
		return persist[WalletView]("get wallet", err)
	}
	if w.Status == "frozen" {
		return fail[WalletView](CodeWalletFrozenErr)
	}
	amt := money.New(req.AmountMinor, money.Currency(w.Currency))
	target := walletOwnerFromRow(w)

	var businessID uuid.UUID
	if w.OwnerType == OwnerBusiness && w.OwnerID.Valid {
		businessID = uuid.UUID(w.OwnerID.Bytes)
	}
	memo := "admin top-up"
	if strings.TrimSpace(req.Reason) != "" {
		memo = "admin top-up: " + strings.TrimSpace(req.Reason)
	}
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		_, e := s.engine.Post(ctx, tx, Spec{
			BusinessID: businessID, Kind: JKindTopup, IdempotencyKey: "topup:" + uuid.NewString(),
			Memo: memo,
			Lines: []Entry{
				Debit(Platform(), KindPlatformFunding, amt),
				Credit(target, w.Kind, amt),
			},
		})
		return e
	})
	if err != nil {
		return persist[WalletView]("top-up post", err)
	}
	bal, err := s.reader.Balance(ctx, w.ID, s.cur)
	if err != nil {
		return persist[WalletView]("balance after top-up", err)
	}
	return httpx.Ok(toWalletView(w, bal), CodeToppedUp)
}

// SetFrozen freezes/unfreezes a wallet by account number (admin). A frozen wallet rejects new posts.
func (s *service) SetFrozen(ctx context.Context, accountNo string, frozen bool) httpx.ServiceResult[WalletView] {
	accountNo = strings.TrimSpace(accountNo)
	if !Verify(accountNo) {
		return fail[WalletView](CodeBadAccountNo)
	}
	w, err := db.New(s.pool).GetWalletByAccountNo(ctx, accountNo)
	if errors.Is(err, pgx.ErrNoRows) {
		return fail[WalletView](CodeWalletNotFound)
	}
	if err != nil {
		return persist[WalletView]("get wallet", err)
	}
	status := "active"
	if frozen {
		status = "frozen"
	}
	updated, err := db.New(s.pool).SetWalletStatus(ctx, db.SetWalletStatusParams{ID: w.ID, Status: status})
	if err != nil {
		return persist[WalletView]("set wallet status", err)
	}
	bal, err := s.reader.Balance(ctx, updated.ID, s.cur)
	if err != nil {
		return persist[WalletView]("balance", err)
	}
	code := CodeUnfrozen
	if frozen {
		code = CodeFrozen
	}
	return httpx.Ok(toWalletView(updated, bal), code)
}

// OwnerWallets returns a business's wallets + the two headline balances (owner Finance read, §10).
func (s *service) OwnerWallets(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[OwnerWalletsView] {
	rows, err := s.reader.ListForOwner(ctx, Business(businessID), s.cur)
	if err != nil {
		return persist[OwnerWalletsView]("list owner wallets", err)
	}
	out := OwnerWalletsView{Available: money.Zero(s.cur), Pending: money.Zero(s.cur), Wallets: make([]WalletView, 0, len(rows))}
	for _, ow := range rows {
		out.Wallets = append(out.Wallets, toWalletView(ow.Wallet, ow.Spendable))
		switch ow.Wallet.Kind {
		case KindAvailable:
			out.Available = ow.Spendable
		case KindPending:
			out.Pending = ow.Spendable
		}
	}
	return httpx.Ok(out, CodeOwnerWallets)
}

// OwnerAutoPayout reads a restaurant's automatic-payout setting off its business `available` wallet's
// scheme (owner Finance, sprint 015 §8a). No wallet yet (a brand-new restaurant with no sales) ⇒ the
// honest answer is "off", not an error.
func (s *service) OwnerAutoPayout(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[AutoPayoutView] {
	w, err := db.New(s.pool).GetBusinessWallet(ctx, db.GetBusinessWalletParams{
		OwnerType: OwnerBusiness, OwnerID: ownerIDArg(Business(businessID)), Kind: KindAvailable, Currency: string(s.cur),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.Ok(AutoPayoutView{Enabled: false}, CodeAutoPayout)
	}
	if err != nil {
		return persist[AutoPayoutView]("get available wallet", err)
	}
	ap := SchemeAutoPayout(w.Scheme)
	if ap == nil {
		return httpx.Ok(AutoPayoutView{Enabled: false}, CodeAutoPayout)
	}
	return httpx.Ok(autoPayoutView(*ap), CodeAutoPayout)
}

// SetOwnerAutoPayout writes scheme.auto_payout on the business `available` wallet (the worker's
// runAutoPayouts loop reads it, §6). It ENSURES the wallet exists first, so a restaurant can turn
// auto-payout on before its first sale. Turning it on needs a destination account; the clearing_window
// and allow_negative parts of the scheme are PRESERVED (whole-document set).
func (s *service) SetOwnerAutoPayout(ctx context.Context, businessID uuid.UUID, req SetAutoPayoutReq) httpx.ServiceResult[AutoPayoutView] {
	if req.Enabled && strings.TrimSpace(req.AccountID) == "" {
		return failFields[AutoPayoutView](CodeValidation, map[string]string{"accountId": "pick an account to send to"})
	}
	if req.MinAmountMinor < 0 {
		return failFields[AutoPayoutView](CodeBadAmount, map[string]string{"minAmountMinor": "must be zero or more"})
	}
	next := AutoPayout{
		Enabled: req.Enabled, Time: strings.TrimSpace(req.Time), Frequency: req.Frequency, Weekday: req.Weekday,
		AccountID: strings.TrimSpace(req.AccountID), MinAmountMinor: req.MinAmountMinor,
	}
	if !next.NormaliseSchedule() { // defaults: daily 06:00 (the Figma default send time)
		return failFields[AutoPayoutView](CodeValidation, map[string]string{"time": "pick a valid time and day"})
	}
	var updated db.Wallet
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		w, e := s.engine.Ensure(ctx, tx, Business(businessID), KindAvailable, s.cur)
		if e != nil {
			return e
		}
		doc := parseScheme(w.Scheme) // preserve clearing_window + allow_negative
		ap := &next
		prev := SchemeAutoPayout(w.Scheme)
		switch {
		case prev != nil && prev.Enabled && next.Enabled && prev.SameSchedule(next):
			ap.LastPeriod = prev.LastPeriod // unchanged schedule: keep the once-per-period guard
		case next.Enabled:
			// Newly enabled or rescheduled: if today's slot already passed, the first payout is the NEXT
			// slot — never an immediate surprise payout.
			if due, period := AutoPayoutDue(AutoPayout{Enabled: true, Time: next.Time, Frequency: next.Frequency, Weekday: next.Weekday}, s.now()); due {
				ap.LastPeriod = period
			}
		}
		scheme := MarshalScheme(doc.ClearingWindow, doc.AllowNegative, ap)
		u, e := db.New(tx).SetWalletScheme(ctx, db.SetWalletSchemeParams{ID: w.ID, Scheme: scheme})
		if e != nil {
			return e
		}
		updated = u
		return nil
	})
	if err != nil {
		return persist[AutoPayoutView]("set auto-payout scheme", err)
	}
	ap := SchemeAutoPayout(updated.Scheme)
	if ap == nil {
		ap = &AutoPayout{}
	}
	return httpx.Ok(autoPayoutView(*ap), CodeAutoPayoutSet)
}

// inTx runs fn in a committed tx (begin → fn → commit; rollback on error).
func (s *service) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// walletOwnerFromRow reconstructs an Owner from a wallet row (for addressing a post at it).
func walletOwnerFromRow(w db.Wallet) Owner {
	if w.OwnerType == OwnerPlatform || !w.OwnerID.Valid {
		return Owner{Type: w.OwnerType, ID: uuid.Nil}
	}
	return Owner{Type: w.OwnerType, ID: uuid.UUID(w.OwnerID.Bytes)}
}
