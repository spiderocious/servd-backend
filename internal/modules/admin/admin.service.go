package admin

import (
	"context"
	"errors"
	"log/slog"
	"servd/backend/internal/platform/otpdelivery"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// operatorSettableFlags is the allow-list of runtime config keys the admin console may read/write
// (RFC §7b). Everything else in config_entries is off-limits to the flags screen — provider
// selection has its own guarded endpoint, and tenant-scoped settings are the owner's, not ops'.
var operatorSettableFlags = []struct{ Key, Label, Def string }{
	{"platform.fee_bps", "Platform fee (basis points)", "0"},
	{"platform.signups_open", "Accept new sign-ups", "true"},
	{"platform.ai_snap_enabled", "AI-Snap globally enabled", "true"},
	{"platform.maintenance_banner", "Maintenance banner text", ""},
}

type service struct {
	repo      Repository
	tokens    Tokens
	otp       Challenge
	sender    Sender
	queue     OTPQueue // optional async delivery; nil ⇒ inline via sender
	providers Providers
	flags     Flags
	money     MoneyOps
	audit     AuditLog
	log       *slog.Logger
}

// NewService builds the admin service. Any of money/sender may be nil in a reduced wiring (tests);
// the service guards those paths.
func NewService(repo Repository, tokens Tokens, otp Challenge, sender Sender, prov Providers, flags Flags, mon MoneyOps, aud AuditLog, log *slog.Logger) *service {
	return &service{repo: repo, tokens: tokens, otp: otp, sender: sender, providers: prov, flags: flags, money: mon, audit: aud, log: log}
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }

func failDiag[T any](c codes.Code, diag string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithDiagnostic(diag))
}

// failMoney turns an error from the money-ops seam (Refund / RetryPayout) into the right failure
// (MO-F1). The money domain carries its failing code with codes.NewError, so a business-rule
// rejection — refund-too-much, payout-not-found, wrong-state — is relayed with its OWN code and
// 4xx status. Only a genuinely uncoded error (a raw infra fault) or a server-fault code falls back
// to CodePersist (500), so a correctly-refused money action no longer masquerades as a server error.
func failMoney[T any](op string, err error) httpx.ServiceResult[T] {
	if c, ok := codes.AsError(err); ok && !c.ServerFaulting() {
		return httpx.Err[T](httpx.NewFailure(c).WithDiagnostic(op + ": " + err.Error()))
	}
	return failDiag[T](CodePersist, op+": "+err.Error())
}

// --- auth ---

// RequestOTP issues a login code to an email IF it belongs to an active operator. The response is
// identical whether or not the email is an operator (no account enumeration; §5a.i) — but the code
// is only ever sent to a real operator. A resend inside the cooldown is a distinct code.
func (s *service) RequestOTP(ctx context.Context, req LoginStartReq) httpx.ServiceResult[struct{}] {
	email := strings.ToLower(strings.TrimSpace(req.Email))
	admin, found, err := s.repo.GetAdminByEmail(ctx, email)
	if err != nil {
		return failDiag[struct{}](CodePersist, "lookup admin: "+err.Error())
	}
	if !found {
		// indistinguishable success — do not reveal that the email isn't an operator.
		return httpx.Ok(struct{}{}, CodeOTPSent)
	}
	code, err := s.otp.Issue(ctx, otpID(admin.ID))
	if err != nil {
		if errors.Is(err, auth.ErrResendTooSoon) {
			return fail[struct{}](CodeOTPResendSoon)
		}
		return failDiag[struct{}](CodePersist, "otp issue: "+err.Error())
	}
	if s.queue != nil {
		// Async: the worker reads the live code back from Redis and sends it (retrying with backoff).
		if err := s.queue.Enqueue(ctx, otpID(admin.ID), admin.Email, otpdelivery.PurposeAdmin); err != nil && s.log != nil {
			s.log.Warn("admin otp enqueue failed", "err", err) // best-effort; code is still valid
		}
	} else if s.sender != nil {
		if err := s.sender.SendOTP(ctx, admin.Email, code); err != nil && s.log != nil {
			s.log.Warn("admin otp send failed", "err", err) // best-effort; code is still valid
		}
	}
	return httpx.Ok(struct{}{}, CodeOTPSent)
}

// VerifyOTP checks the code and, on success, mints an aud:admin token carrying the operator's role
// perms. Attempt-capping + expiry map to distinct codes so the client (and trace) can tell them
// apart; the wire message stays generic.
func (s *service) VerifyOTP(ctx context.Context, req LoginVerifyReq) httpx.ServiceResult[SessionView] {
	email := strings.ToLower(strings.TrimSpace(req.Email))
	admin, found, err := s.repo.GetAdminByEmail(ctx, email)
	if err != nil {
		return failDiag[SessionView](CodePersist, "lookup admin: "+err.Error())
	}
	if !found {
		return fail[SessionView](CodeNotAnAdmin)
	}
	if err := s.otp.Verify(ctx, otpID(admin.ID), strings.TrimSpace(req.Code)); err != nil {
		switch {
		case errors.Is(err, auth.ErrNoChallenge):
			return fail[SessionView](CodeOTPExpired)
		case errors.Is(err, auth.ErrWrongCode):
			return fail[SessionView](CodeOTPWrong)
		case errors.Is(err, auth.ErrTooManyTries):
			return fail[SessionView](CodeOTPTooMany)
		default:
			return failDiag[SessionView](CodePersist, "otp verify: "+err.Error())
		}
	}
	perms := auth.AdminRolePerms(admin.Role)
	tok, expUnix, err := s.tokens.MintAdmin(admin.ID, admin.Role, perms)
	if err != nil {
		return failDiag[SessionView](CodePersist, "mint: "+err.Error())
	}
	_ = s.repo.TouchSeen(ctx, admin.ID)
	s.writeAudit(ctx, "", admin.ID, admin.Role, audit.ActionSignedIn, map[string]any{"console": "admin"})
	return httpx.Ok(SessionView{
		Token:     tok,
		ExpiresAt: time.Unix(expUnix, 0).UTC(),
		Admin:     adminView(admin, perms),
	}, CodeLoggedIn)
}

func (s *service) Me(ctx context.Context, p Principal) httpx.ServiceResult[AdminView] {
	a, found, err := s.repo.GetAdmin(ctx, p.AdminID)
	if err != nil {
		return failDiag[AdminView](CodePersist, "lookup admin: "+err.Error())
	}
	if !found {
		return fail[AdminView](CodeAdminNotFound)
	}
	return httpx.Ok(adminView(a, auth.AdminRolePerms(a.Role)), CodeMe)
}

// --- config / flags ---

func (s *service) ListConfig(ctx context.Context) httpx.ServiceResult[[]FlagView] {
	out := make([]FlagView, 0, len(operatorSettableFlags))
	for _, f := range operatorSettableFlags {
		out = append(out, FlagView{Key: f.Key, Value: s.flags.GetGlobalString(ctx, f.Key, f.Def), Label: f.Label})
	}
	return httpx.Ok(out, CodeConfigList)
}

func (s *service) SetConfig(ctx context.Context, p Principal, req SetFlagReq) httpx.ServiceResult[FlagView] {
	var meta *struct{ Key, Label, Def string }
	for i := range operatorSettableFlags {
		if operatorSettableFlags[i].Key == req.Key {
			meta = &operatorSettableFlags[i]
			break
		}
	}
	if meta == nil {
		return httpx.Err[FlagView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"key": "not an operator-settable flag"}))
	}
	by := p.AdminID
	if err := s.flags.SetGlobal(ctx, req.Key, req.Value, &by); err != nil {
		return failDiag[FlagView](CodePersist, "set flag: "+err.Error())
	}
	s.writeAudit(ctx, "", p.AdminID, p.Role, audit.ActionFlagChanged, map[string]any{"key": req.Key, "value": req.Value})
	return httpx.Ok(FlagView{Key: req.Key, Value: req.Value, Label: meta.Label}, CodeConfigSet)
}

// --- providers ---

func (s *service) ListProviders(ctx context.Context) httpx.ServiceResult[[]ProviderView] {
	caps := s.providers.Capabilities()
	out := make([]ProviderView, 0, len(caps))
	for _, c := range caps {
		out = append(out, ProviderView{
			Capability: c,
			Active:     s.providers.Active(ctx, c),
			Available:  s.providers.RegisteredNames(c),
		})
	}
	return httpx.Ok(out, CodeProviderList)
}

func (s *service) SwitchProvider(ctx context.Context, p Principal, req SwitchProviderReq) httpx.ServiceResult[ProviderView] {
	by := p.AdminID
	if err := s.providers.Switch(ctx, req.Capability, req.Name, &by); err != nil {
		// unknown capability or unregistered name — a 422, not a 500.
		return httpx.Err[ProviderView](httpx.NewFailure(CodeBadProvider).
			WithFields(map[string]string{"name": err.Error()}))
	}
	s.writeAudit(ctx, "", p.AdminID, p.Role, audit.ActionProviderSwitched, map[string]any{"capability": req.Capability, "name": req.Name})
	return httpx.Ok(ProviderView{
		Capability: req.Capability, Active: s.providers.Active(ctx, req.Capability),
		Available: s.providers.RegisteredNames(req.Capability),
	}, CodeProviderSet)
}

// --- businesses ---

func (s *service) ListBusinesses(ctx context.Context, req ListBusinessesQuery) httpx.ServiceResult[BusinessPage] {
	page := req.Page
	if page < 1 {
		page = 1
	}
	size := req.Size
	if size < 1 || size > 100 {
		size = 20
	}
	var search, status *string
	if t := strings.TrimSpace(req.Search); t != "" {
		search = &t
	}
	if t := strings.TrimSpace(req.Status); t != "" {
		status = &t
	}
	rows, err := s.repo.ListBusinesses(ctx, db.AdminListBusinessesParams{
		Search: search, Status: status, Lim: int32(size), Off: int32((page - 1) * size),
	})
	if err != nil {
		return failDiag[BusinessPage](CodePersist, "list businesses: "+err.Error())
	}
	total, err := s.repo.CountBusinesses(ctx, search, status)
	if err != nil {
		return failDiag[BusinessPage](CodePersist, "count businesses: "+err.Error())
	}
	items := make([]BusinessRow, 0, len(rows))
	for _, r := range rows {
		items = append(items, businessRow(r))
	}
	return httpx.Ok(BusinessPage{Items: items, Total: total, Page: page, Size: size}, CodeBusinessList)
}

func (s *service) GetBusiness(ctx context.Context, id uuid.UUID) httpx.ServiceResult[BusinessDetailView] {
	row, found, err := s.repo.BusinessDetail(ctx, id)
	if err != nil {
		return failDiag[BusinessDetailView](CodePersist, "business detail: "+err.Error())
	}
	if !found {
		return fail[BusinessDetailView](CodeBusinessNotFound)
	}
	return httpx.Ok(businessDetail(row), CodeBusinessDetail)
}

func (s *service) SuspendBusiness(ctx context.Context, p Principal, id uuid.UUID, req SuspendReq) httpx.ServiceResult[BusinessDetailView] {
	row, found, err := s.repo.BusinessDetail(ctx, id)
	if err != nil {
		return failDiag[BusinessDetailView](CodePersist, "business detail: "+err.Error())
	}
	if !found {
		return fail[BusinessDetailView](CodeBusinessNotFound)
	}
	if row.Status == "suspended" {
		return fail[BusinessDetailView](CodeNotSuspendable)
	}
	if err := s.repo.Suspend(ctx, id, strings.TrimSpace(req.Reason), p.AdminID); err != nil {
		return failDiag[BusinessDetailView](CodePersist, "suspend: "+err.Error())
	}
	// Revoke the tenant's live refresh sessions so suspension actually bites (BUG-08): without this
	// the suspended owner keeps minting fresh access tokens for the 30-day refresh window. Access
	// tokens already issued still validate until they expire (≤15m); the money-route suspension gate
	// closes that short window for the money-moving + payout paths.
	if err := s.repo.RevokeBusinessSessions(ctx, id); err != nil {
		return failDiag[BusinessDetailView](CodePersist, "revoke sessions: "+err.Error())
	}
	s.writeAudit(ctx, id.String(), p.AdminID, p.Role, audit.ActionBusinessSuspended, map[string]any{"reason": req.Reason})
	return s.GetBusinessAs(ctx, id, CodeBusinessSuspended)
}

func (s *service) ReactivateBusiness(ctx context.Context, p Principal, id uuid.UUID) httpx.ServiceResult[BusinessDetailView] {
	row, found, err := s.repo.BusinessDetail(ctx, id)
	if err != nil {
		return failDiag[BusinessDetailView](CodePersist, "business detail: "+err.Error())
	}
	if !found {
		return fail[BusinessDetailView](CodeBusinessNotFound)
	}
	if row.Status != "suspended" {
		return fail[BusinessDetailView](CodeNotReactivatable)
	}
	if err := s.repo.Reactivate(ctx, id); err != nil {
		return failDiag[BusinessDetailView](CodePersist, "reactivate: "+err.Error())
	}
	s.writeAudit(ctx, id.String(), p.AdminID, p.Role, audit.ActionBusinessReactivated, nil)
	return s.GetBusinessAs(ctx, id, CodeBusinessReactivated)
}

// GetBusinessAs re-reads the business and returns it under a given success code (used after a state
// change so the response carries the action's code, not the generic detail code).
func (s *service) GetBusinessAs(ctx context.Context, id uuid.UUID, code codes.Code) httpx.ServiceResult[BusinessDetailView] {
	row, found, err := s.repo.BusinessDetail(ctx, id)
	if err != nil {
		return failDiag[BusinessDetailView](CodePersist, "business detail: "+err.Error())
	}
	if !found {
		return fail[BusinessDetailView](CodeBusinessNotFound)
	}
	return httpx.Ok(businessDetail(row), code)
}

// --- money ops ---

func (s *service) IssueRefund(ctx context.Context, p Principal, req AdminRefundReq) httpx.ServiceResult[struct{}] {
	if s.money == nil {
		return failDiag[struct{}](CodePersist, "money ops not wired")
	}
	bizID, err := uuid.Parse(req.BusinessID)
	if err != nil {
		return fail[struct{}](CodeValidation)
	}
	payID, err := uuid.Parse(req.PaymentID)
	if err != nil {
		return fail[struct{}](CodeValidation)
	}
	cur := money.NGN
	if strings.TrimSpace(req.Currency) != "" {
		cur = money.Currency(strings.ToUpper(req.Currency))
	}
	amt := money.New(req.AmountMinor, cur) // 0 = full refund; the payment service interprets zero
	if err := s.money.Refund(ctx, bizID, payID, amt, req.Reason); err != nil {
		return failMoney[struct{}]("refund", err)
	}
	action := audit.ActionRefundIssued
	if req.AmountMinor > 0 {
		action = audit.ActionPartialRefund
	}
	s.writeAudit(ctx, bizID.String(), p.AdminID, p.Role, action, map[string]any{"paymentId": payID.String(), "amountMinor": req.AmountMinor})
	return httpx.Ok(struct{}{}, CodeRefundIssued)
}

func (s *service) RetryPayout(ctx context.Context, p Principal, req AdminPayoutRetryReq) httpx.ServiceResult[struct{}] {
	if s.money == nil {
		return failDiag[struct{}](CodePersist, "money ops not wired")
	}
	bizID, err := uuid.Parse(req.BusinessID)
	if err != nil {
		return fail[struct{}](CodeValidation)
	}
	payoutID, err := uuid.Parse(req.PayoutID)
	if err != nil {
		return fail[struct{}](CodeValidation)
	}
	if err := s.money.RetryPayout(ctx, bizID, payoutID); err != nil {
		return failMoney[struct{}]("retry payout", err)
	}
	s.writeAudit(ctx, bizID.String(), p.AdminID, p.Role, audit.ActionPayoutRetried, map[string]any{"payoutId": payoutID.String()})
	return httpx.Ok(struct{}{}, CodePayoutRetried)
}

// --- dashboards / trace / audit ---

func (s *service) Dashboard(ctx context.Context) httpx.ServiceResult[DashboardView] {
	c, err := s.repo.PlatformCounts(ctx)
	if err != nil {
		return failDiag[DashboardView](CodePersist, "counts: "+err.Error())
	}
	return httpx.Ok(DashboardView{
		BusinessesTotal: c.BusinessesTotal, BusinessesActive: c.BusinessesActive,
		BusinessesSuspended: c.BusinessesSuspended, SubsTrialing: c.SubsTrialing,
		SubsActive: c.SubsActive, SubsPastDue: c.SubsPastDue,
		PayoutsPending: c.PayoutsPending, PayoutsProcessing: c.PayoutsProcessing,
	}, CodeDashboard)
}

func (s *service) ListCodes(ctx context.Context) httpx.ServiceResult[[]CodeView] {
	all := codes.All()
	out := make([]CodeView, 0, len(all))
	for _, c := range all {
		out = append(out, codeView(c, messages.Get(messages.DefaultLocale, c.MessageKey)))
	}
	return httpx.Ok(out, CodeCodeList)
}

func (s *service) TraceCode(ctx context.Context, identity string) httpx.ServiceResult[CodeView] {
	c, ok := codes.Lookup(strings.TrimSpace(identity))
	if !ok {
		return fail[CodeView](CodeCodeNotFound)
	}
	return httpx.Ok(codeView(c, messages.Get(messages.DefaultLocale, c.MessageKey)), CodeCodeTrace)
}

func (s *service) ListAudit(ctx context.Context, req AuditQuery) httpx.ServiceResult[[]AuditView] {
	events, err := s.audit.List(ctx, audit.Query{BusinessID: req.BusinessID, Action: req.Action, Limit: req.Limit})
	if err != nil {
		return failDiag[[]AuditView](CodePersist, "audit list: "+err.Error())
	}
	out := make([]AuditView, 0, len(events))
	for _, e := range events {
		out = append(out, auditView(e))
	}
	return httpx.Ok(out, CodeAuditList)
}

// --- operators ---

func (s *service) ListAdmins(ctx context.Context) httpx.ServiceResult[[]AdminView] {
	rows, err := s.repo.ListAdmins(ctx)
	if err != nil {
		return failDiag[[]AdminView](CodePersist, "list admins: "+err.Error())
	}
	out := make([]AdminView, 0, len(rows))
	for _, a := range rows {
		out = append(out, adminView(a, auth.AdminRolePerms(a.Role)))
	}
	return httpx.Ok(out, CodeAdminList)
}

func (s *service) CreateAdmin(ctx context.Context, p Principal, req CreateAdminReq) httpx.ServiceResult[AdminView] {
	if !validRole(req.Role) {
		return fail[AdminView](CodeBadRole)
	}
	// F-031: you can only hand out a role whose permissions you hold yourself.
	if !holdsAllOf(p.Perms, req.Role) {
		return fail[AdminView](CodeCannotGrant)
	}
	a, err := s.repo.CreateAdmin(ctx, db.CreateAdminUserParams{
		Email: strings.ToLower(strings.TrimSpace(req.Email)), Name: strings.TrimSpace(req.Name),
		Role: req.Role, Active: true,
	})
	if err != nil {
		return failDiag[AdminView](CodePersist, "create admin: "+err.Error())
	}
	s.writeAudit(ctx, "", p.AdminID, p.Role, audit.ActionRoleChanged, map[string]any{"invited": a.Email, "role": a.Role})
	return httpx.Ok(adminView(a, auth.AdminRolePerms(a.Role)), CodeAdminCreated)
}

func (s *service) UpdateAdmin(ctx context.Context, p Principal, id uuid.UUID, req UpdateAdminReq) httpx.ServiceResult[AdminView] {
	a, found, err := s.repo.GetAdmin(ctx, id)
	if err != nil {
		return failDiag[AdminView](CodePersist, "lookup admin: "+err.Error())
	}
	if !found {
		return fail[AdminView](CodeAdminNotFound)
	}
	roleChange := req.Role != nil && *req.Role != a.Role
	deactivate := req.Active != nil && !*req.Active
	// F-031: nobody promotes or deactivates themselves.
	if id == p.AdminID && (roleChange || deactivate) {
		return fail[AdminView](CodeSelfChange)
	}
	// ...nor changes someone more powerful than themselves (that would let a support operator demote or
	// lock out a super admin).
	if !holdsAllOf(p.Perms, a.Role) {
		return fail[AdminView](CodeCannotGrant)
	}
	if req.Role != nil {
		if !validRole(*req.Role) {
			return fail[AdminView](CodeBadRole)
		}
		if !holdsAllOf(p.Perms, *req.Role) {
			return fail[AdminView](CodeCannotGrant)
		}
	}
	// There must always be an active super admin to recover from a mistake.
	if a.Role == auth.AdminRoleSuper && a.Active && (roleChange || deactivate) {
		all, lerr := s.repo.ListAdmins(ctx)
		if lerr != nil {
			return failDiag[AdminView](CodePersist, "list admins: "+lerr.Error())
		}
		supers := 0
		for _, o := range all {
			if o.Role == auth.AdminRoleSuper && o.Active {
				supers++
			}
		}
		if supers <= 1 {
			return fail[AdminView](CodeLastSuperAdmin)
		}
	}
	if req.Role != nil {
		if err := s.repo.SetRole(ctx, id, *req.Role); err != nil {
			return failDiag[AdminView](CodePersist, "set role: "+err.Error())
		}
		a.Role = *req.Role
	}
	if req.Active != nil {
		if err := s.repo.SetActive(ctx, id, *req.Active); err != nil {
			return failDiag[AdminView](CodePersist, "set active: "+err.Error())
		}
		a.Active = *req.Active
	}
	s.writeAudit(ctx, "", p.AdminID, p.Role, audit.ActionRoleChanged, map[string]any{"target": a.Email, "role": a.Role, "active": a.Active})
	return httpx.Ok(adminView(a, auth.AdminRolePerms(a.Role)), CodeAdminUpdated)
}

// EnsureBootstrap upserts the env-provided super_admin so the console is reachable on a fresh
// deploy. Idempotent; called at boot. Empty email is a no-op (no bootstrap configured).
func (s *service) EnsureBootstrap(ctx context.Context, email, name string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil
	}
	_, err := s.repo.UpsertBootstrap(ctx, email, strings.TrimSpace(name))
	return err
}

// --- helpers ---

func (s *service) writeAudit(ctx context.Context, businessID string, actorID uuid.UUID, role, action string, details map[string]any) {
	if s.audit == nil {
		return
	}
	actor := actorID.String()
	if err := s.audit.Write(ctx, audit.Event{
		BusinessID: businessID,
		Actor:      audit.Actor{UserID: actor, Role: "admin:" + role},
		Action:     action, Details: details, Where: "admin-console",
	}); err != nil && s.log != nil {
		s.log.Warn("admin audit write failed", "action", action, "err", err)
	}
}

func otpID(adminID uuid.UUID) string { return "admin:" + adminID.String() }

// holdsAllOf reports whether a permission set contains every permission of an admin role (the no-escalation
// rule: you may only grant what you hold).
func holdsAllOf(have []string, role string) bool {
	for _, p := range auth.AdminRolePerms(role) {
		if !auth.HasPerm(have, p) {
			return false
		}
	}
	return true
}

func validRole(r string) bool {
	switch r {
	case auth.AdminRoleSuper, auth.AdminRoleSupport, auth.AdminRoleFinanceOps, auth.AdminRoleReadOnly:
		return true
	default:
		return false
	}
}
