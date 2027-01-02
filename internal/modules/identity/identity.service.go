package identity

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"servd/backend/internal/cosmos/access"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/cosmos/templates"
	"strings"
	"time"
	"unicode/utf8"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/geoip"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/otpdelivery"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// otpStore is the OTP seam the service depends on (auth.OTPStore satisfies it). Kept narrow and
// local so service tests can stub it without Redis.
type otpStore interface {
	Issue(ctx context.Context, id string) (string, error)
	Verify(ctx context.Context, id, code string) error
	// Reinstate puts a just-verified code back (a paused person's refused sign-in must not burn it).
	Reinstate(ctx context.Context, id, code string) error
}

// otpQueue schedules asynchronous OTP delivery (outbox → worker). When configured, the request path
// only issues the code + enqueues; the worker sends it and retries with backoff. nil ⇒ send inline.
type otpQueue interface {
	Enqueue(ctx context.Context, id, to string, purpose otpdelivery.Purpose) error
}

// providerResolver is the subset of the providers.Registry the service uses — resolves the active
// OTP sender and emailer at call time (global selection, RFC §4f).
type providerResolver interface {
	OTP(ctx context.Context) (providers.OtpSender, error)
	Email(ctx context.Context) (providers.Emailer, error)
}

// authCodeStore is the cross-app login-handoff code seam (sprint 011). auth.AuthCodeStore satisfies
// it; kept narrow + local so service tests can stub it without Redis. nil ⇒ the handoff endpoints are
// not configured (Authorize/Exchange fail closed).
type authCodeStore interface {
	Issue(ctx context.Context, p auth.AuthCodePayload) (string, error)
	Consume(ctx context.Context, code string) (auth.AuthCodePayload, error)
}

// service is the identity business logic (RFC §5). Typed in, ServiceResult out; never sees gin.
type service struct {
	repo      Repository
	issuer    *auth.Issuer
	otp       otpStore
	providers providerResolver
	otpQueue  otpQueue // async OTP delivery; nil ⇒ inline send (tests / no worker)
	currency  string   // platform default currency for a new business (NGN today)
	maxRoles  int      // plan cap on custom roles (v1 flat cap)
	// onboarding runs after a new business's signup commits — the server wires it to
	// subscription.EnsureTrialing (start the 14-day trial). A one-way seam: identity never imports
	// the subscription module. A nil hook or a hook error never fails signup (best-effort).
	onboarding func(ctx context.Context, businessID uuid.UUID) error
	// billing is the subscription seam for onboarding checkout (F7). nil ⇒ onboarding billing endpoints
	// fail closed. Wired at the composition root to the subscription module.
	billing BillingSeam
	// seats caps how many people may open the Kitchen/Waiter apps (plan limits, D22-10/16). nil ⇒ unlimited.
	seats SeatLimits
	// seatLim holds seat limits fetched before a transaction began (see seatLimitMap); nil = look them up.
	seatLim map[string]int64
	// geo resolves a login IP to a human location for the signed-in-devices list (owner gap d). It
	// defaults to a no-op (location stays null); a real provider is opt-in and never blocks login.
	geo geoip.Resolver
	// authCodes mints/consumes the cross-app login-handoff codes (sprint 011). nil ⇒ the handoff is not
	// configured and Authorize/Exchange fail closed (CodeRedirectNotAllowed / CodeCodeInvalid).
	authCodes authCodeStore
	// allowedRedirectOrigins is the set of app origins (scheme://host[:port]) a code may redirect to.
	// Empty ⇒ fail closed: every authorize is rejected. Built from config at construction.
	allowedRedirectOrigins map[string]struct{}
	// signInEvent emits a best-effort outbox event on a new owner sign-in (drives the "new sign-in"
	// security email, 06). It runs OUTSIDE the login tx (the session is already committed and the email
	// is enrichment, not integrity), so it uses the standalone pool enqueue wired at the root. nil ⇒ off.
	signInEvent func(ctx context.Context, businessID uuid.UUID, kind string, payload any)
}

// ServiceOption configures the service.
type ServiceOption func(*service)

// WithOTPQueue makes OTP delivery asynchronous: RequestOTP/login/signup enqueue an outbox event the
// worker delivers (with retry) instead of calling the email provider inside the request.
// errDuplicateMembership is a tx-internal sentinel: the invited identity already holds this exact role
// in this business (sprint 021 D13). Mapped to CodeStaffAlreadyInRole after the tx rolls back.
var errDuplicateMembership = errors.New("identity: duplicate membership")

func WithOTPQueue(q otpQueue) ServiceOption { return func(s *service) { s.otpQueue = q } }

func WithMaxCustomRoles(n int) ServiceOption { return func(s *service) { s.maxRoles = n } }
func WithCurrency(c string) ServiceOption    { return func(s *service) { s.currency = c } }

// WithGeoIP wires a geo-IP resolver for session locations (owner gap d). Omitted ⇒ no-op (locations
// stay null). A nil resolver is ignored so callers can pass one unconditionally.
func WithGeoIP(r geoip.Resolver) ServiceOption {
	return func(s *service) {
		if r != nil {
			s.geo = r
		}
	}
}

// WithOnboardingHook sets the post-signup hook (start the trial). Best-effort; see the field doc.
func WithOnboardingHook(h func(ctx context.Context, businessID uuid.UUID) error) ServiceOption {
	return func(s *service) { s.onboarding = h }
}

// BillingSeam is the one-way seam the onboarding wizard's checkout step (F7) calls into — implemented by
// the subscription module and wired at the composition root, so identity never imports subscription.
// It exposes exactly the three operations the wizard needs: list plans, start a hosted add-card session,
// and start the subscription (which attaches the card-on-file + begins the 1-month trial).
type BillingSeam interface {
	ListPlans(ctx context.Context) ([]OnboardingPlan, error)
	// StartSubscription creates the pending_setup subscription on the chosen plan/cycle with the card-up-
	// front trial (ChargeNow=0, priced from the plan), and returns the hosted add-card URL the FE opens.
	// In dev the mock tokenizes synchronously (the sub activates on the webhook); in prod the owner adds
	// the card on the hosted page. Returns the URL + the billing email used.
	StartSubscription(ctx context.Context, businessID uuid.UUID, planCode, cycle, email string) (hostedURL string, err error)
	// HasPlatformPlan reports whether the business really has a platform-plan subscription. The onboarding
	// gate trusts this, never a client-set step flag (F-037).
	HasPlatformPlan(ctx context.Context, businessID uuid.UUID) (bool, error)
}

// WithBillingSeam wires the subscription seam for onboarding checkout. nil ⇒ the onboarding billing
// endpoints fail closed (checkout not configured on this deploy).
func WithBillingSeam(b BillingSeam) ServiceOption {
	return func(s *service) { s.billing = b }
}

// WithSignInEvent wires the best-effort new-sign-in outbox emitter (drives the 06 security email). A
// nil fn is ignored (no sign-in emails). Emitted outside the login tx — see the field doc.
func WithSignInEvent(fn func(ctx context.Context, businessID uuid.UUID, kind string, payload any)) ServiceOption {
	return func(s *service) {
		if fn != nil {
			s.signInEvent = fn
		}
	}
}

// WithAuthCodes wires the cross-app login-handoff code store (sprint 011). A nil store is ignored, so
// a deploy that never configured the handoff keeps Authorize/Exchange failing closed.
func WithAuthCodes(store authCodeStore) ServiceOption {
	return func(s *service) {
		if store != nil {
			s.authCodes = store
		}
	}
}

// WithAllowedRedirectOrigins sets the auth-code redirect allow-list (sprint 011 §3). Each entry is
// normalized to its origin (scheme://host[:port]); unparseable or blank entries are dropped. The
// resulting set is the ONLY thing authorize will mint a redirect for — an empty set rejects all.
func WithAllowedRedirectOrigins(origins []string) ServiceOption {
	return func(s *service) {
		set := make(map[string]struct{}, len(origins))
		for _, o := range origins {
			if norm, ok := normalizeOrigin(o); ok {
				set[norm] = struct{}{}
			}
		}
		s.allowedRedirectOrigins = set
	}
}

// NewService assembles the identity service.
func NewService(repo Repository, issuer *auth.Issuer, otp otpStore, pr providerResolver, opts ...ServiceOption) *service {
	s := &service{
		repo:                   repo,
		issuer:                 issuer,
		otp:                    otp,
		providers:              pr,
		currency:               "NGN",
		maxRoles:               20,
		geo:                    geoip.NewNoop(nil),
		allowedRedirectOrigins: map[string]struct{}{}, // empty ⇒ fail closed until WithAllowedRedirectOrigins
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// --- validation helpers ---

var (
	emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	slugRe  = regexp.MustCompile(`[^a-z0-9]+`)
)

func validEmail(s string) bool { return emailRe.MatchString(strings.TrimSpace(s)) }

func slugify(name string) string {
	s := slugRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "-")
	s = strings.Trim(s, "-")
	if s == "" {
		s = "business"
	}
	// append a short random suffix so slugs never collide across businesses
	return fmt.Sprintf("%s-%s", s, uuid.NewString()[:8])
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }

func failFields[T any](c codes.Code, fields map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(fields))
}

// trimPtr trims an optional string, returning nil for an empty/blank one (so a blank form field
// clears the stored value rather than storing "").
func trimPtr(p *string) *string {
	if p == nil {
		return nil
	}
	t := strings.TrimSpace(*p)
	if t == "" {
		return nil
	}
	return &t
}

// blankToNil maps a (possibly blank) value to a nullable column value: "" ⇒ nil, else a pointer to
// the trimmed string.
func blankToNil(s string) *string {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil
	}
	return &t
}

// =========================================================================================
// OTP: request + verify (RFC §5c). The flow is challenge-first: request a code, then either
// sign up (new email) or log in (existing) with the verified address.
// =========================================================================================

// RequestOTP issues a code for an email and sends it via the active OTP provider. The address is
// the challenge identity. Resend is cooldown-capped in the store.
func (s *service) RequestOTP(ctx context.Context, in OTPRequestInput) httpx.ServiceResult[OTPChallengeView] {
	addr := strings.TrimSpace(strings.ToLower(in.Address))
	if !validEmail(addr) {
		return failFields[OTPChallengeView](CodeValidation, map[string]string{"address": "a valid email is required"})
	}
	code, err := s.otp.Issue(ctx, addr)
	if errors.Is(err, auth.ErrResendTooSoon) {
		return fail[OTPChallengeView](CodeOTPResendTooSoon)
	}
	if err != nil {
		return httpx.Err[OTPChallengeView](httpx.NewFailure(CodePersist).WithDiagnostic("otp issue: " + err.Error()))
	}
	if err := s.deliverOTP(ctx, addr, code); err != nil {
		return httpx.Err[OTPChallengeView](httpx.NewFailure(CodeOTPSendFailed).WithDiagnostic(err.Error()))
	}
	return httpx.Ok(OTPChallengeView{Address: addr, ExpiresIn: 600}, CodeOTPSent)
}

// =========================================================================================
// Auth-method negotiation (design: auth-method-negotiation-design.md). The client calls the
// high-level INTENT (/auth/login or /auth/signup) with just {email} to START a flow; the server
// decides the credential step and returns a ChallengeView. The OTP code is NOT requested by the
// client as a separate primitive — issuing/sending it is an internal consequence of the intent.
// Submitting the code to the SAME endpoint (with `code` present) runs the verify path below.
// =========================================================================================

const otpTTLSeconds = 600

// deliverOTP hands an issued code to delivery. With a queue configured it only enqueues (the worker
// sends + retries, so a provider outage never blocks or fails the request, and known/unknown-account
// login responses take the same time); without one it sends inline through the active provider.
func (s *service) deliverOTP(ctx context.Context, addr, code string) error {
	if s.otpQueue != nil {
		if err := s.otpQueue.Enqueue(ctx, addr, addr, otpdelivery.PurposeUser); err != nil {
			return fmt.Errorf("enqueue otp: %w", err)
		}
		return nil
	}
	sender, err := s.providers.OTP(ctx)
	if err != nil {
		return fmt.Errorf("resolve otp provider: %w", err)
	}
	if err := sender.SendOTP(ctx, providers.Recipient{Channel: "email", Address: addr}, code); err != nil {
		return fmt.Errorf("send otp: %w", err)
	}
	return nil
}

// issueChallenge issues an OTP into the store for addr, and — only when `send` is true — delivers it
// over email. The store write (code + resend cooldown) ALWAYS happens regardless of `send`, so the
// cooldown/resend-too-soon behaviour is identical whether or not we actually mail the code. That is
// what keeps login-initiate byte-identical for a known vs unknown account (no enumeration): the sole
// difference between the two is whether an email left the building, never the response or the timing
// of a second request. Returns a ChallengeView on success, or a mapped failure.
func (s *service) issueChallenge(ctx context.Context, addr string, send bool) httpx.ServiceResult[ChallengeView] {
	code, err := s.otp.Issue(ctx, addr)
	if errors.Is(err, auth.ErrResendTooSoon) {
		return fail[ChallengeView](CodeOTPResendTooSoon)
	}
	if err != nil {
		return httpx.Err[ChallengeView](httpx.NewFailure(CodePersist).WithDiagnostic("otp issue: " + err.Error()))
	}
	if send {
		if err := s.deliverOTP(ctx, addr, code); err != nil {
			return httpx.Err[ChallengeView](httpx.NewFailure(CodeOTPSendFailed).WithDiagnostic(err.Error()))
		}
	}
	return httpx.Ok(ChallengeView{Challenge: "otp", Channel: "email", ExpiresIn: otpTTLSeconds}, CodeChallengeIssued)
}

// LoginInitiate starts a login: look up the account and issue the OTP challenge. The email is sent
// ONLY when the account exists — a login attempt against an unknown email gets the identical
// ChallengeView but no email (we won't mail a login code to someone with no account). The response
// reveals nothing either way; a client surfaces a GENERIC post-countdown hint ("check spam, or this
// account may not exist"), never a definite signal, since the API never confirms existence.
func (s *service) LoginInitiate(ctx context.Context, email string) httpx.ServiceResult[ChallengeView] {
	addr := strings.TrimSpace(strings.ToLower(email))
	if !validEmail(addr) {
		return failFields[ChallengeView](CodeValidation, map[string]string{"email": "a valid email is required"})
	}
	// Does an account exist for this email? We send only if so. The lookup result never changes the
	// response shape — it only gates the actual email send.
	_, exists, err := s.repo.FindUserByEmailAnyBusiness(ctx, addr)
	if err != nil {
		return httpx.Err[ChallengeView](httpx.NewFailure(CodePersist).WithDiagnostic("find user: " + err.Error()))
	}
	return s.issueChallenge(ctx, addr, exists)
}

// SignupInitiate starts a signup: always issue AND send the OTP. A signup email is new by
// definition, so there is nothing to leak by sending; an email that happens to already have an
// account still just gets a code (it is their address) and is rejected later at the create step with
// email_taken, after the OTP is verified.
func (s *service) SignupInitiate(ctx context.Context, email string) httpx.ServiceResult[ChallengeView] {
	addr := strings.TrimSpace(strings.ToLower(email))
	if !validEmail(addr) {
		return failFields[ChallengeView](CodeValidation, map[string]string{"email": "a valid email is required"})
	}
	return s.issueChallenge(ctx, addr, true)
}

// verifyOTP consumes a challenge, mapping store errors to codes. Returns a failure result (zero T)
// on any problem, or an OK sentinel the caller discards.
func (s *service) verifyOTP(ctx context.Context, addr, code string) *httpx.Failure {
	err := s.otp.Verify(ctx, addr, code)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, auth.ErrNoChallenge):
		f := httpx.NewFailure(CodeOTPNoChallenge)
		return &f
	case errors.Is(err, auth.ErrWrongCode):
		f := httpx.NewFailure(CodeOTPWrong)
		return &f
	case errors.Is(err, auth.ErrTooManyTries):
		f := httpx.NewFailure(CodeOTPTooManyTries)
		return &f
	default:
		f := httpx.NewFailure(CodePersist).WithDiagnostic("otp verify: " + err.Error())
		return &f
	}
}

// builtinRole is one of the preset roles every business is seeded with at signup (FLAG-25),
// alongside the immutable Owner. They carry kind "builtin" (distinct from "owner" and "custom"),
// so the roles UI can badge them "can't be changed", they don't count against the custom-role cap
// (CountCustomRoles is kind='custom' only), and they can't be deleted (DeleteRole is kind='custom'
// only) or edited (UpdateRole rejects kind "builtin", below) — a business that wants a tweaked
// variant clones one into a custom role instead.
type builtinRole struct {
	name       string
	perms      []string
	apps       []string // staff apps this preset may sign in to (A-02)
	branchOnly bool
}

// builtinRoles is the preset taxonomy seeded at signup — Manager/Cashier/Kitchen/Waiter. The
// permission sets mirror the frontend's SEED_ROLES spec (team-data.ts) exactly so the designed UI
// (role picker, "can't be changed" badges, per-role permission lists) reads the same from real data
// as it did from the mock. Owner is created separately (it alone is kind "owner"). Built with the
// auth.Perm* constants so a renamed permission is a compile error here, not a silent drift.
func builtinRoles() []builtinRole {
	spec := []struct {
		key        string
		apps       []string
		branchOnly bool
	}{
		{"manager", []string{AppKitchen, AppWaiter}, false},
		{"cashier", []string{AppWaiter}, false},
		{"kitchen", []string{AppKitchen}, true},
		{"waiter", []string{AppWaiter}, true},
	}
	out := make([]builtinRole, 0, len(spec))
	for _, sp := range spec {
		t, ok := templates.Business(sp.key)
		if !ok {
			continue
		}
		out = append(out, builtinRole{name: t.Name, perms: templates.Strings(t.Permissions), apps: sp.apps, branchOnly: sp.branchOnly})
	}
	return out
}

// ownerPerms is every permission the Owner template holds (sprint 022: the catalogue, not the old 15).
func ownerPerms() []string {
	t, _ := templates.Business("owner")
	return templates.Strings(t.Permissions)
}

// =========================================================================================
// Signup: provision business + default branch + owner role + builtin roles + owner user,
// atomically (RFC §5f). OTP for the email must have been verified in the same call (code required
// in the input).
// =========================================================================================

// SignupInputWithCode carries the signup fields plus the OTP code proving email ownership.
type SignupInputWithCode struct {
	SignupInput
	Code string `json:"code"`
	// Device is derived server-side from the request (User-Agent + client IP), NOT from the body —
	// the controller sets it after binding. Owner gap d: seeds the signed-in-devices list.
	Device DeviceInfo `json:"-"`
}

// Signup creates a new business and its owner. Idempotency at the HTTP layer; here we enforce the
// email is globally unique (one owner identity per email) and verify the OTP first.
func (s *service) Signup(ctx context.Context, in SignupInputWithCode) httpx.ServiceResult[TokenView] {
	email := strings.TrimSpace(strings.ToLower(in.Email))
	fields := map[string]string{}
	if strings.TrimSpace(in.BusinessName) == "" {
		fields["businessName"] = "required"
	}
	if strings.TrimSpace(in.OwnerName) == "" {
		fields["ownerName"] = "required"
	}
	if !validEmail(email) {
		fields["email"] = "a valid email is required"
	}
	if strings.TrimSpace(in.Code) == "" {
		fields["code"] = "required"
	}
	// Bound every free-text field (QA AC-06..10): the same 80-rune business-name cap the add-a-branch path uses.
	if utf8.RuneCountInString(strings.TrimSpace(in.BusinessName)) > maxBusinessNameLen {
		fields["businessName"] = "must be 80 characters or fewer"
	}
	if utf8.RuneCountInString(strings.TrimSpace(in.OwnerName)) > 100 {
		fields["ownerName"] = "must be 100 characters or fewer"
	}
	if len(email) > 254 {
		fields["email"] = "a valid email is required"
	}
	if utf8.RuneCountInString(strings.TrimSpace(in.State)) > 80 || utf8.RuneCountInString(strings.TrimSpace(in.LGA)) > 80 {
		fields["state"] = "is too long"
	}
	if len(fields) > 0 {
		return failFields[TokenView](CodeValidation, fields)
	}

	if f := s.verifyOTP(ctx, email, in.Code); f != nil {
		return httpx.Err[TokenView](*f)
	}

	// Sprint 021: one IDENTITY per email (global-unique on the identities table), many businesses under
	// it (D1/D4 — an owner may run several restaurants). So signup no longer rejects a known email; it
	// finds-or-creates the identity and provisions a NEW business + Owner membership under it. (The old
	// FindUserByEmailAnyBusiness/CodeEmailTaken one-account rule is retired here.)
	var (
		biz   BusinessRow
		user  UserRow
		perms = ownerPerms()
	)
	ownerName := strings.TrimSpace(in.OwnerName)
	err := s.repo.Tx(ctx, func(r Repository) error {
		ident, _, ierr := r.FindOrCreateIdentity(ctx, email, ownerName, nil)
		if ierr != nil {
			return fmt.Errorf("find-or-create identity: %w", ierr)
		}
		var typ *string
		if t := strings.TrimSpace(in.Type); t != "" {
			typ = &t
		}
		b, err := r.CreateBusiness(ctx, strings.TrimSpace(in.BusinessName), slugify(in.BusinessName), typ, "Africa/Lagos", s.currency)
		if err != nil {
			return fmt.Errorf("create business: %w", err)
		}
		biz = b
		// Seed the default branch's address from signup (state/lga are NG ref-data NAMES). Blank → nil,
		// so a signup that skipped the address just leaves the branch address unset (owner can edit later).
		var branchState, branchLGA *string
		if v := strings.TrimSpace(in.State); v != "" {
			branchState = &v
		}
		if v := strings.TrimSpace(in.LGA); v != "" {
			branchLGA = &v
		}
		branch, err := r.CreateBranch(ctx, b.ID, "Main", branchState, branchLGA, true)
		if err != nil {
			return fmt.Errorf("create branch: %w", err)
		}
		role, err := r.CreateRole(ctx, b.ID, "Owner", "owner", perms, false, nil, nil)
		if err != nil {
			return fmt.Errorf("create role: %w", err)
		}
		_ = r.SetRoleTemplate(ctx, b.ID, role.ID, "owner", templates.Version())
		// Seed the built-in preset roles (FLAG-25) in the same tx as Owner, so a new business starts
		// with Manager/Cashier/Kitchen/Waiter rather than only Owner — the taxonomy the Staff/Roles
		// UI (and its "invite staff" role picker) is designed around.
		for _, br := range builtinRoles() {
			if brole, err := r.CreateRole(ctx, b.ID, br.name, "builtin", sanitizePerms(br.perms), br.branchOnly, nil, br.apps); err == nil {
				_ = r.SetRoleTemplate(ctx, b.ID, brole.ID, strings.ToLower(br.name), templates.Version())
			} else {
				return fmt.Errorf("create builtin role %q: %w", br.name, err)
			}
		}
		rid := role.ID
		bid := branch.ID
		u, err := r.CreateUser(ctx, NewUser{
			BusinessID:   b.ID,
			IdentityID:   ident.ID,
			Name:         ownerName,
			Email:        &email,
			RoleID:       &rid,
			HomeBranchID: &bid,
		})
		if err != nil {
			return fmt.Errorf("create user: %w", err)
		}
		user = u
		// Credentials belong to the identity (sprint 021), shared across all this person's memberships.
		if err := r.UpsertCredentialsByIdentity(ctx, ident.ID, nil, nil); err != nil {
			return fmt.Errorf("create credentials: %w", err)
		}
		// Emit the signup event in the SAME tx (transactional outbox): it is durable only if the
		// whole provisioning commits. The worker fans it out (welcome email / admin audit / SSE).
		if err := r.Enqueue(ctx, EventBusinessCreated, &b.ID, &branch.ID, map[string]any{
			"businessId":   b.ID.String(),
			"businessName": b.Name,
			"ownerName":    u.Name,
			"ownerEmail":   email,
		}); err != nil {
			return fmt.Errorf("enqueue business.created: %w", err)
		}
		return nil
	})
	if err != nil {
		return httpx.Err[TokenView](httpx.NewFailure(CodePersist).WithDiagnostic(err.Error()))
	}

	// Start the 14-day trial (RFC §3g.v). Best-effort: a hook failure is logged by the hook itself
	// and never blocks sign-in — the renewal worker + a billing read both tolerate a missing sub,
	// and a later EnsureTrialing call (idempotent) backfills it.
	if s.onboarding != nil {
		_ = s.onboarding(ctx, biz.ID)
	}

	pair, failure := s.mintSession(ctx, user, biz.ID, perms, "", auth.AudOwner, in.Device)
	if failure != nil {
		return httpx.Err[TokenView](*failure)
	}

	view := TokenView{Tokens: pair, User: toUserView(user, perms, s.roleNameFor(ctx, biz.ID, user))}

	// Cross-app handoff (sprint 013): if the caller (the accounts app) supplied a target + redirect,
	// mint a one-time code so the new owner's session can be established on the target app's ORIGIN —
	// the same code the login path issues via /auth/authorize. A new business always creates an OWNER,
	// so the only valid target here is the owner app; a mismatched or disallowed target/redirect is a
	// handoff-config error on the caller's side, not a reason to fail the (already-committed) signup —
	// we return the tokens without a code and let the caller fall back. Only attempt when the handoff
	// store is configured and both fields are present.
	if s.authCodes != nil && strings.TrimSpace(in.Target) != "" && strings.TrimSpace(in.RedirectURI) != "" {
		if code, ok := s.issueSignupHandoff(ctx, user, biz.ID, in); ok {
			view.HandoffCode = code
		}
	}

	return httpx.Ok(view, CodeSignedUp)
}

// SignupIdentity is the SLIMMED, identity-only signup (sprint 021 F5, RFC §5.3 Step A). Phase 2 body is
// just {email, name, code}: verify the OTP, create the identity + credentials (NO business, NO membership,
// NO trial), and mint a short-lived identity token the accounts app carries into the onboarding wizard
// (Step B). Business/branch/role provisioning lives in CreateBusinessForIdentity (/auth/onboarding/
// businesses), not here. An email that already has an identity is NOT rejected (D4: a person may sign up
// to start another restaurant) — we just return its identity + a fresh token so the wizard can proceed.
func (s *service) SignupIdentity(ctx context.Context, in SignupIdentityInput) httpx.ServiceResult[AccessesView] {
	email := strings.TrimSpace(strings.ToLower(in.Email))
	name := strings.TrimSpace(in.Name)
	fields := map[string]string{}
	if name == "" {
		fields["name"] = "required"
	}
	if !validEmail(email) {
		fields["email"] = "a valid email is required"
	}
	if strings.TrimSpace(in.Code) == "" {
		fields["code"] = "required"
	}
	if len(fields) > 0 {
		return failFields[AccessesView](CodeValidation, fields)
	}
	if f := s.verifyOTP(ctx, email, in.Code); f != nil {
		return httpx.Err[AccessesView](*f)
	}
	var phone *string
	if p := strings.TrimSpace(in.Phone); p != "" {
		phone = &p
	}
	var ident IdentityRow
	err := s.repo.Tx(ctx, func(r Repository) error {
		id, _, ierr := r.FindOrCreateIdentity(ctx, email, name, phone)
		if ierr != nil {
			return fmt.Errorf("find-or-create identity: %w", ierr)
		}
		ident = id
		// Seed the identity's credential row (OTP-login identity; no password yet). Idempotent for an
		// existing identity.
		if cerr := r.UpsertCredentialsByIdentity(ctx, id.ID, nil, nil); cerr != nil {
			return fmt.Errorf("create credentials: %w", cerr)
		}
		return nil
	})
	if err != nil {
		return httpx.Err[AccessesView](httpx.NewFailure(CodePersist).WithDiagnostic(err.Error()))
	}
	// List any accesses the identity already has (a brand-new one has none → the FE routes to the wizard;
	// an existing identity signing up again lands on its picker with its businesses + the new wizard).
	memberships, mErr := s.repo.ListMembershipsForIdentity(ctx, ident.ID)
	if mErr != nil {
		return httpx.Err[AccessesView](httpx.NewFailure(CodePersist).WithDiagnostic("list memberships: " + mErr.Error()))
	}
	accesses := make([]AccessView, 0, len(memberships))
	for _, m := range memberships {
		accesses = append(accesses, flattenMembershipToAccesses(m)...)
	}
	token, _, tErr := s.issuer.MintIdentity(ident.ID)
	if tErr != nil {
		return httpx.Err[AccessesView](httpx.NewFailure(CodePersist).WithDiagnostic("mint identity token: " + tErr.Error()))
	}
	return httpx.Ok(AccessesView{
		IdentityID: ident.ID.String(), DisplayName: ident.Name, Email: ident.Email,
		IdentityToken: token, ExpiresIn: int(s.issuer.IdentityTTL().Seconds()), Accesses: accesses,
	}, CodeSignedUpIdentity)
}

// issueSignupHandoff mints a one-time cross-app login code for a freshly-created owner, so the accounts
// app can redirect the browser into the owner app's /auth/callback (which exchanges it for a session on
// that origin). It mirrors Authorize's issue path but takes the already-provisioned user directly — no
// OTP to verify (signup already proved email ownership and burned that OTP). Returns ok=false, without
// error, on any handoff-config problem (unknown target, disallowed redirect) so a bad handoff can never
// fail an otherwise-successful signup; the caller simply gets no code and falls back.
func (s *service) issueSignupHandoff(ctx context.Context, user UserRow, businessID uuid.UUID, in SignupInputWithCode) (string, bool) {
	wantAud, ok := audienceForTarget(in.Target)
	if !ok || wantAud != auth.AudOwner {
		// A new business owner can only be handed to the owner app; anything else is a caller error.
		return "", false
	}
	if !s.redirectAllowed(in.RedirectURI) {
		return "", false
	}
	code, err := s.authCodes.Issue(ctx, auth.AuthCodePayload{
		UserID:      user.ID.String(),
		BusinessID:  businessID.String(),
		Audience:    auth.AudOwner,
		IssuingIP:   strings.TrimSpace(in.Device.IP),
		RedirectURI: strings.TrimSpace(in.RedirectURI),
	})
	if err != nil {
		return "", false
	}
	return code, true
}

// =========================================================================================
// Login: OTP-verified passwordless sign-in for an existing owner/staff (RFC §5a).
// =========================================================================================

// LoginInput is an email + the OTP code proving ownership.
type LoginInput struct {
	Email string `json:"email"`
	Code  string `json:"code"`
	// Device is derived server-side (User-Agent + client IP), set by the controller after binding —
	// never trusted from the body. Owner gap d.
	Device DeviceInfo `json:"-"`
}

// Login signs in an existing user by verified email. Unknown email → user-not-found (the code
// tells the client to offer signup).
// memberDisabled reports whether the owner has disabled this person's access (users.status). Only an
// explicit non-active status blocks; an empty status (rows from before the column existed in fakes) is
// treated as active. F-001: this is checked at every point a session or hand-off code is minted.
func memberDisabled(u UserRow) bool { return u.Status != "" && u.Status != "active" }

func (s *service) Login(ctx context.Context, in LoginInput) httpx.ServiceResult[TokenView] {
	email := strings.TrimSpace(strings.ToLower(in.Email))
	if !validEmail(email) || strings.TrimSpace(in.Code) == "" {
		return failFields[TokenView](CodeValidation, map[string]string{"email": "email and code are required"})
	}
	if f := s.verifyOTP(ctx, email, in.Code); f != nil {
		return httpx.Err[TokenView](*f)
	}
	user, found, err := s.repo.FindUserByEmailAnyBusiness(ctx, email)
	if err != nil {
		return httpx.Err[TokenView](httpx.NewFailure(CodePersist).WithDiagnostic("find user: " + err.Error()))
	}
	if !found {
		return fail[TokenView](CodeUserNotFound)
	}
	if memberDisabled(user) {
		_ = s.otp.Reinstate(ctx, email, in.Code)
		return fail[TokenView](CodeAccessDisabled)
	}
	perms, err := s.PermissionsFor(ctx, user.BusinessID, user.ID)
	if err != nil {
		return httpx.Err[TokenView](httpx.NewFailure(CodePersist).WithDiagnostic("perms: " + err.Error()))
	}
	aud := s.audienceFor(ctx, user)
	pair, failure := s.mintSession(ctx, user, user.BusinessID, perms, "", aud, in.Device)
	if failure != nil {
		return httpx.Err[TokenView](*failure)
	}
	return httpx.Ok(TokenView{Tokens: pair, User: toUserView(user, perms, s.roleNameFor(ctx, user.BusinessID, user))}, CodeLoggedIn)
}

// =========================================================================================
// Cross-app login handoff (sprint 011): /auth/authorize mints a one-time code bound to the user +
// audience + issuing IP + an allow-listed redirect; /auth/exchange burns it for the real tokens.
// =========================================================================================

// appTargets maps an app SLUG (what the FE redirects with, ?target=<app>) to the token AUDIENCE the
// user must hold to enter it. Audiences are only three (owner|staff|admin, from the user's role
// kind), so kitchen and waiter — both staffed by non-owner roles — share the staff audience. A slug
// not in this map is unknown and fails closed at authorize.
var appTargets = map[string]string{
	"owner":   auth.AudOwner,
	"kitchen": auth.AudStaff,
	"waiter":  auth.AudStaff,
	"admin":   auth.AudAdmin,
}

// audienceForTarget resolves an app slug to its required audience. ok=false for an unknown/blank slug.
func audienceForTarget(target string) (string, bool) {
	aud, ok := appTargets[strings.ToLower(strings.TrimSpace(target))]
	return aud, ok
}

// normalizeOrigin reduces a URL (or a bare origin) to its canonical origin "scheme://host[:port]",
// lower-casing scheme + host. ok=false if it has no scheme or host (so a relative or junk value can
// never match an allow-list entry). The default port for the scheme is dropped so that
// "https://app.example.com" and "https://app.example.com:443" compare equal.
func normalizeOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if scheme == "" || host == "" {
		return "", false
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host = host + ":" + port
	}
	return scheme + "://" + host, true
}

// redirectAllowed reports whether a redirectUri's ORIGIN is on the allow-list. An unparseable URI or
// an empty allow-list (fail closed) returns false.
func (s *service) redirectAllowed(redirectURI string) bool {
	origin, ok := normalizeOrigin(redirectURI)
	if !ok {
		return false
	}
	_, allowed := s.allowedRedirectOrigins[origin]
	return allowed
}

// Authorize mints a one-time cross-app login code after a verified OTP, for a target app the user is
// allowed to enter and a redirect whose origin is on the server-side allow-list. It returns
// {code, redirectUri}; the caller (accounts.) redirects the browser to redirectUri?code=<code>. The
// code is bound to {userID, businessID, audience, issuing IP, redirectURI} and lives 60s, single-use.
//
// The allow-list check and the target check both run BEFORE minting — an un-allow-listed redirect or
// an unknown/forbidden target never produces a code (open-redirect guard, RFC §3).
func (s *service) Authorize(ctx context.Context, in AuthorizeInput) httpx.ServiceResult[AuthorizeView] {
	if s.authCodes == nil {
		// handoff not configured on this deploy ⇒ fail closed, same shape as a disallowed redirect.
		return fail[AuthorizeView](CodeRedirectNotAllowed)
	}
	// Two auth paths (sprint 021):
	//  (a) handoff mode — {email, code}: one OTP → the single membership for that email (legacy, app→
	//      accounts→back). BusinessID optional; when the email has several memberships, it selects one.
	//  (b) direct-mode pick — {identityToken, businessId}: the picker already verified one OTP via
	//      /auth/accesses and holds a short-lived identity token; BusinessID names the chosen access.
	usingToken := strings.TrimSpace(in.IdentityToken) != ""
	email := strings.TrimSpace(strings.ToLower(in.Email))
	if !usingToken && (!validEmail(email) || strings.TrimSpace(in.Code) == "") {
		return failFields[AuthorizeView](CodeValidation, map[string]string{"email": "email and code (or an identity token) are required"})
	}
	// Resolve the target app → required audience, and validate the redirect origin, BEFORE spending the
	// OTP or touching the user — a bad target/redirect must never mint, and need not consume a code.
	wantAud, ok := audienceForTarget(in.Target)
	if !ok {
		return failFields[AuthorizeView](CodeRedirectNotAllowed, map[string]string{"target": "unknown target app"})
	}
	if !s.redirectAllowed(in.RedirectURI) {
		return failFields[AuthorizeView](CodeRedirectNotAllowed, map[string]string{"redirectUri": "redirect origin is not allowed"})
	}

	var identID uuid.UUID // set when the OTP path resolves the identity (used to explain a disabled access, F-001)
	var (
		user  UserRow
		found bool
		err   error
	)
	if usingToken {
		// Verify the identity token (aud must be "identity"); resolve the chosen membership by businessId.
		claims, verr := s.issuer.Verify(strings.TrimSpace(in.IdentityToken))
		if verr != nil || claims.Audience != auth.AudIdentity {
			return fail[AuthorizeView](CodeCodeInvalid)
		}
		bizID, perr := uuid.Parse(strings.TrimSpace(in.BusinessID))
		if perr != nil {
			return failFields[AuthorizeView](CodeValidation, map[string]string{"businessId": "a valid businessId is required"})
		}
		user, found, err = s.repo.FindMembership(ctx, claims.UserID, bizID)
	} else {
		if f := s.verifyOTP(ctx, email, in.Code); f != nil {
			return httpx.Err[AuthorizeView](*f)
		}
		// With a businessId, pick that specific membership (multi-business, D1); otherwise fall back to the
		// identity's first membership (single-membership email — the common case).
		if ident, ok2, ierr := s.repo.FindIdentityByEmail(ctx, email); ierr != nil {
			return httpx.Err[AuthorizeView](httpx.NewFailure(CodePersist).WithDiagnostic("find identity: " + ierr.Error()))
		} else if ok2 {
			identID = ident.ID
			if bz := strings.TrimSpace(in.BusinessID); bz != "" {
				if bizID, perr := uuid.Parse(bz); perr == nil {
					user, found, err = s.repo.FindMembership(ctx, ident.ID, bizID)
				}
			}
			if !found && err == nil {
				if ms, lerr := s.repo.ListMembershipsForIdentity(ctx, ident.ID); lerr != nil {
					err = lerr
				} else if len(ms) > 0 {
					user, found, err = s.repo.GetUser(ctx, ms[0].BusinessID, ms[0].UserID)
				}
			}
		}
	}
	if err != nil {
		return httpx.Err[AuthorizeView](httpx.NewFailure(CodePersist).WithDiagnostic("resolve membership: " + err.Error()))
	}
	if !found {
		// The access list hides disabled memberships, so a person whose only access was disabled lands here.
		// Tell them it was paused rather than that no such user exists (F-001).
		if identID != uuid.Nil {
			if dis, derr := s.repo.HasDisabledMembership(ctx, identID); derr == nil && dis {
				_ = s.otp.Reinstate(ctx, email, in.Code)
				return fail[AuthorizeView](CodeAccessDisabled)
			}
		}
		return fail[AuthorizeView](CodeUserNotFound)
	}
	if memberDisabled(user) {
		_ = s.otp.Reinstate(ctx, email, in.Code)
		return fail[AuthorizeView](CodeAccessDisabled)
	}
	// Does this account belong in the app it's opening? Two levels:
	//  - AUDIENCE: the role kind (owner vs staff) must match the target app's audience.
	//  - APP: within the staff audience, kitchen and waiter share one audience, so the audience gate
	//    alone lets a Kitchen staffer into the waiter app (and vice-versa). We resolve the account's
	//    *correct app* from its role NAME and, whenever that differs from the requested target, redirect
	//    them there instead — the OTP is already spent, so we never dead-end: we mint a code (bound to
	//    the account's REAL audience) and name the app they should open. Only when the correct app is
	//    genuinely ambiguous (a custom staff role that maps to neither kitchen nor waiter, opening the
	//    wrong audience's door) do we fall back to the mismatch error so the FE shows the app picker.
	role, roleOK := s.roleFor(ctx, user)
	userAud := audienceForRole(role, roleOK)
	wantApp := strings.ToLower(strings.TrimSpace(in.Target))
	corrected := ""
	switch {
	case userAud == auth.AudOwner:
		// An owner-kind account belongs in the owner app, wherever it knocked.
		if wantApp != "owner" {
			corrected = "owner"
		}
	case wantAud != auth.AudStaff:
		// A staff account at the owner/admin door: send it to its one app if the role has exactly one,
		// otherwise we can't name it → hard mismatch (the FE shows the pick-an-app interstitial).
		var apps []string
		if roleOK {
			apps = role.Apps
		}
		c, ok := routeStaffApp(apps, wantApp)
		if !ok || c == "" {
			return fail[AuthorizeView](CodeCodeAudienceMismatch)
		}
		corrected = c
	default:
		// A staff account at the kitchen/waiter door: the ROLE's `apps` decide (A-02).
		var apps []string
		if roleOK {
			apps = role.Apps
		}
		c, ok := routeStaffApp(apps, wantApp)
		if !ok {
			return fail[AuthorizeView](CodeCodeAudienceMismatch)
		}
		corrected = c
	}
	code, err := s.authCodes.Issue(ctx, auth.AuthCodePayload{
		UserID:     user.ID.String(),
		BusinessID: user.BusinessID.String(),
		Audience:   userAud,
		IssuingIP:  strings.TrimSpace(in.Device.IP),
		// On a corrected redirect the server doesn't know the other app's origin, so the code carries no
		// redirect binding (Exchange validates audience + IP, never the redirectUri); the FE redirects
		// to the correct app's callback from its own env. On a normal match we keep the client's redirect.
		RedirectURI: func() string {
			if corrected != "" {
				return ""
			}
			return strings.TrimSpace(in.RedirectURI)
		}(),
	})
	if err != nil {
		return httpx.Err[AuthorizeView](httpx.NewFailure(CodePersist).WithDiagnostic("mint auth code: " + err.Error()))
	}
	if corrected != "" {
		roleName := ""
		if roleOK {
			roleName = role.Name
		}
		return httpx.Ok(AuthorizeView{
			Code:            code,
			CorrectedTarget: corrected,
			RoleName:        roleName,
			DisplayName:     user.Name,
		}, CodeCodeIssued)
	}
	return httpx.Ok(AuthorizeView{Code: code, RedirectURI: strings.TrimSpace(in.RedirectURI)}, CodeCodeIssued)
}

// flattenMembershipToAccesses turns one membership row into one-or-more pickable accesses (F3):
//   - owner-kind role → exactly one access on the "owner" app (owner roles carry apps = {});
//   - staff role → one access per app in the role's `apps` ({kitchen}, {waiter}, or both);
//   - a staff role with no apps (shouldn't happen — resolveRoleApps guarantees ≥1) yields nothing.
func flattenMembershipToAccesses(m MembershipRow) []AccessView {
	roleName, roleKind := "", ""
	if m.RoleName != nil {
		roleName = *m.RoleName
	}
	if m.RoleKind != nil {
		roleKind = *m.RoleKind
	}
	base := AccessView{
		BusinessID: m.BusinessID.String(), BusinessName: m.BusinessName, BusinessSlug: m.BusinessSlug,
		RoleName: roleName, RoleKind: roleKind,
	}
	if m.RoleID.Valid {
		base.RoleID = uuid.UUID(m.RoleID.Bytes).String()
	}
	if roleKind == "owner" {
		a := base
		a.App = "owner"
		return []AccessView{a}
	}
	out := make([]AccessView, 0, len(m.RoleApps))
	for _, app := range m.RoleApps {
		a := base
		a.App = app
		out = append(out, a)
	}
	return out
}

// ListAccesses verifies one OTP for an email, then returns every access the identity holds (direct-mode
// login, F3) plus a short-lived identity token the picker uses to authorize each pick without re-spending
// the OTP. An unknown email that passes OTP (it won't — no challenge) or an identity with no memberships
// returns an empty list, which the FE routes into onboarding.
func (s *service) ListAccesses(ctx context.Context, in AccessesInput) httpx.ServiceResult[AccessesView] {
	email := strings.TrimSpace(strings.ToLower(in.Email))
	if !validEmail(email) || strings.TrimSpace(in.Code) == "" {
		return failFields[AccessesView](CodeValidation, map[string]string{"email": "email and code are required"})
	}
	if f := s.verifyOTP(ctx, email, in.Code); f != nil {
		return httpx.Err[AccessesView](*f)
	}
	ident, found, err := s.repo.FindIdentityByEmail(ctx, email)
	if err != nil {
		return httpx.Err[AccessesView](httpx.NewFailure(CodePersist).WithDiagnostic("find identity: " + err.Error()))
	}
	if !found {
		return fail[AccessesView](CodeUserNotFound)
	}
	memberships, err := s.repo.ListMembershipsForIdentity(ctx, ident.ID)
	if err != nil {
		return httpx.Err[AccessesView](httpx.NewFailure(CodePersist).WithDiagnostic("list memberships: " + err.Error()))
	}
	accesses := make([]AccessView, 0, len(memberships))
	for _, m := range memberships {
		accesses = append(accesses, flattenMembershipToAccesses(m)...)
	}
	token, _, err := s.issuer.MintIdentity(ident.ID)
	if err != nil {
		return httpx.Err[AccessesView](httpx.NewFailure(CodePersist).WithDiagnostic("mint identity token: " + err.Error()))
	}
	return httpx.Ok(AccessesView{
		IdentityID:    ident.ID.String(),
		DisplayName:   ident.Name,
		Email:         ident.Email,
		IdentityToken: token,
		ExpiresIn:     int(s.issuer.IdentityTTL().Seconds()),
		Accesses:      accesses,
	}, CodeAccessesListed)
}

// MyAccesses lists every access for the identity behind an AUTHENTICATED session (sprint 021 F8 — the
// in-app business/access switcher). Unlike ListAccesses it needs no OTP: the caller is already signed in,
// so we resolve userID → identity → memberships. No identity token is minted (the switcher hands off via
// /auth/authorize {identityToken} only in direct mode; in-app it re-auths through the normal handoff,
// which the FE drives with the session — the switcher mints its own via a fresh /auth/accesses when it
// needs to cross origins, or the app's guard path). Returns the same AccessView list for a consistent UI.
func (s *service) MyAccesses(ctx context.Context, userID uuid.UUID) httpx.ServiceResult[AccessesView] {
	u, found, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return httpx.Err[AccessesView](httpx.NewFailure(CodePersist).WithDiagnostic("get user: " + err.Error()))
	}
	if !found {
		return fail[AccessesView](CodeUserNotFound)
	}
	ident, found, err := s.repo.GetIdentity(ctx, u.IdentityID)
	if err != nil {
		return httpx.Err[AccessesView](httpx.NewFailure(CodePersist).WithDiagnostic("get identity: " + err.Error()))
	}
	if !found {
		return fail[AccessesView](CodeUserNotFound)
	}
	memberships, err := s.repo.ListMembershipsForIdentity(ctx, ident.ID)
	if err != nil {
		return httpx.Err[AccessesView](httpx.NewFailure(CodePersist).WithDiagnostic("list memberships: " + err.Error()))
	}
	accesses := make([]AccessView, 0, len(memberships))
	for _, m := range memberships {
		accesses = append(accesses, flattenMembershipToAccesses(m)...)
	}
	// Mint a short-lived identity token so the switcher can cross origins via /auth/authorize
	// {identityToken, businessId} (same mechanism as direct-mode pick) without a fresh OTP.
	token, _, err := s.issuer.MintIdentity(ident.ID)
	if err != nil {
		return httpx.Err[AccessesView](httpx.NewFailure(CodePersist).WithDiagnostic("mint identity token: " + err.Error()))
	}
	return httpx.Ok(AccessesView{
		IdentityID: ident.ID.String(), DisplayName: ident.Name, Email: ident.Email,
		IdentityToken: token, ExpiresIn: int(s.issuer.IdentityTTL().Seconds()), Accesses: accesses,
	}, CodeAccessesListed)
}

// roleFor loads a user's role row (name + kind). ok=false for an unassigned/foreign/erroring role.
func (s *service) roleFor(ctx context.Context, user UserRow) (RoleRow, bool) {
	if !user.RoleID.Valid {
		return RoleRow{}, false
	}
	role, found, err := s.repo.GetRole(ctx, user.BusinessID, uuid.UUID(user.RoleID.Bytes))
	if err != nil || !found {
		return RoleRow{}, false
	}
	return role, true
}

// audienceForRole maps a role row to a token audience (owner-kind → owner, else the least-privileged
// staff). Mirrors audienceFor but works from an already-loaded role, so Authorize fetches it once.
func audienceForRole(role RoleRow, ok bool) string {
	if ok && role.Kind == "owner" {
		return auth.AudOwner
	}
	return auth.AudStaff
}

// Exchange trades a one-time code for the real token pair (same TokenView /auth/login returns). It
// burns the code atomically (single-use), then validates the bindings: issuing IP == exchanging IP,
// and the exchanging app's audience == the code's audience. On success it reloads the user + their
// current permissions and mints a fresh session (so the tokens reflect live perms, not a snapshot).
func (s *service) Exchange(ctx context.Context, in ExchangeInput) httpx.ServiceResult[TokenView] {
	if s.authCodes == nil {
		return fail[TokenView](CodeCodeInvalid)
	}
	code := strings.TrimSpace(in.Code)
	if code == "" {
		return fail[TokenView](CodeCodeInvalid)
	}
	// Resolve the exchanging app → expected audience up front; an unknown X-Servd-App slug can't match
	// any code, so treat it as an audience mismatch (fail closed) rather than leaking a different signal.
	wantAud, ok := audienceForTarget(in.App)
	if !ok {
		// still burn the code below is impossible here (we haven't consumed yet); reject before consuming
		// so a probe with a junk app header can't be used to drain codes. Audience mismatch, 403.
		return fail[TokenView](CodeCodeAudienceMismatch)
	}
	// Burn first (atomic GETDEL): a code is spent on the first exchange attempt regardless of what the
	// binding checks say, so a replay — even a racing one — can never succeed twice.
	payload, err := s.authCodes.Consume(ctx, code)
	if err != nil {
		if errors.Is(err, auth.ErrAuthCodeInvalid) {
			return fail[TokenView](CodeCodeInvalid)
		}
		return httpx.Err[TokenView](httpx.NewFailure(CodePersist).WithDiagnostic("consume auth code: " + err.Error()))
	}
	// IP-bind: the browser exchanging must be the one the code was minted for. Blank on either side
	// (e.g. IP couldn't be resolved) is treated as a mismatch — fail closed.
	exchIP := strings.TrimSpace(in.Device.IP)
	if payload.IssuingIP == "" || exchIP == "" || payload.IssuingIP != exchIP {
		return fail[TokenView](CodeCodeIPMismatch)
	}
	// Audience-bind: the app exchanging must be the audience the code was bound to.
	if payload.Audience != wantAud {
		return fail[TokenView](CodeCodeAudienceMismatch)
	}
	userID, err := uuid.Parse(payload.UserID)
	if err != nil {
		return fail[TokenView](CodeCodeInvalid)
	}
	businessID, err := uuid.Parse(payload.BusinessID)
	if err != nil {
		return fail[TokenView](CodeCodeInvalid)
	}
	user, found, err := s.repo.GetUser(ctx, businessID, userID)
	if err != nil {
		return httpx.Err[TokenView](httpx.NewFailure(CodePersist).WithDiagnostic("get user: " + err.Error()))
	}
	if !found {
		return fail[TokenView](CodeCodeInvalid)
	}
	if memberDisabled(user) {
		return fail[TokenView](CodeAccessDisabled)
	}
	perms, err := s.PermissionsFor(ctx, user.BusinessID, user.ID)
	if err != nil {
		return httpx.Err[TokenView](httpx.NewFailure(CodePersist).WithDiagnostic("perms: " + err.Error()))
	}
	// Re-derive the audience from the live user rather than trusting the code's stored value for the
	// mint — if the user's role changed in the 60s window, the token reflects the truth now. (The
	// binding check above still uses the stored audience: it answers "was this code for this app".)
	aud := s.audienceFor(ctx, user)
	pair, failure := s.mintSession(ctx, user, user.BusinessID, perms, "", aud, in.Device)
	if failure != nil {
		return httpx.Err[TokenView](*failure)
	}
	return httpx.Ok(TokenView{Tokens: pair, User: toUserView(user, perms, s.roleNameFor(ctx, user.BusinessID, user))}, CodeCodeExchanged)
}

// =========================================================================================
// Refresh + logout (RFC §5b): rotate the opaque refresh token, re-mint the access token.
// =========================================================================================

type RefreshInput struct {
	RefreshToken string `json:"refreshToken"`
}

// Refresh rotates a refresh token and mints a fresh access token. Rotation invalidates the old
// refresh (single-use) — a replayed old token won't match and fails as invalid.
func (s *service) Refresh(ctx context.Context, in RefreshInput) httpx.ServiceResult[TokenView] {
	raw := strings.TrimSpace(in.RefreshToken)
	if raw == "" {
		return fail[TokenView](CodeInvalidRefresh)
	}
	hash := auth.HashToken(raw)
	sess, found, err := s.repo.GetSessionByRefresh(ctx, hash)
	if err != nil {
		return httpx.Err[TokenView](httpx.NewFailure(CodePersist).WithDiagnostic("session lookup: " + err.Error()))
	}
	if !found {
		// Reuse detection: this token was already rotated away. Someone is replaying an old refresh token
		// (stolen, or a stale client), so the session it belonged to is revoked outright.
		if prev, ok, perr := s.repo.SessionByPrevRefresh(ctx, hash); perr == nil && ok {
			_ = s.repo.RevokeSessionByID(ctx, prev.ID)
		}
		return fail[TokenView](CodeInvalidRefresh)
	}
	if time.Now().After(sess.ExpiresAt) {
		return fail[TokenView](CodeInvalidRefresh)
	}
	user, found, err := s.repo.GetUser(ctx, sess.BusinessID, sess.UserID)
	if err != nil || !found {
		return fail[TokenView](CodeInvalidRefresh)
	}
	if memberDisabled(user) {
		return fail[TokenView](CodeAccessDisabled)
	}
	perms, err := s.PermissionsFor(ctx, user.BusinessID, user.ID)
	if err != nil {
		return httpx.Err[TokenView](httpx.NewFailure(CodePersist).WithDiagnostic("perms: " + err.Error()))
	}

	newRaw, newHash := auth.NewRefreshToken()
	newExp := time.Now().Add(s.issuer.RefreshTTL())
	if _, won, err := s.repo.RotateSession(ctx, sess.ID, hash, newHash, newExp); err != nil {
		return httpx.Err[TokenView](httpx.NewFailure(CodePersist).WithDiagnostic("rotate: " + err.Error()))
	} else if !won { // two requests raced with the same token: only one may win; treat the loser as reuse
		_ = s.repo.RevokeSessionByID(ctx, sess.ID)
		return fail[TokenView](CodeInvalidRefresh)
	}

	aud := s.audienceFor(ctx, user)
	access, accessExp, err := s.mintAccess(user, user.BusinessID, perms, "", aud, sess.ID.String())
	if err != nil {
		return httpx.Err[TokenView](httpx.NewFailure(CodePersist).WithDiagnostic("mint: " + err.Error()))
	}
	pair := auth.TokenPair{
		Access: access, Refresh: newRaw, AccessExp: accessExp, RefreshExp: newExp,
	}
	return httpx.Ok(TokenView{Tokens: pair, User: toUserView(user, perms, s.roleNameFor(ctx, user.BusinessID, user))}, CodeRefreshed)
}

type LogoutInput struct {
	SessionID string
	UserID    uuid.UUID
}

// Logout revokes the current session (refresh token can no longer rotate). Access tokens still
// validate until they expire (no revocation in v1) — the sid is the hook for a future denylist.
func (s *service) Logout(ctx context.Context, in LogoutInput) httpx.ServiceResult[struct{}] {
	sid, err := uuid.Parse(in.SessionID)
	if err != nil {
		return httpx.Ok(struct{}{}, CodeSignedOut) // nothing to revoke; idempotent sign-out
	}
	if err := s.repo.RevokeSession(ctx, sid, in.UserID); err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("revoke: " + err.Error()))
	}
	return httpx.Ok(struct{}{}, CodeSignedOut)
}

// =========================================================================================
// PIN: set + verify for POS/device passcode unlock (RFC §5d). 5 fails locks the device row.
// =========================================================================================

// SetPIN sets/replaces a user's PIN (hashed). Owner/manager action or self-serve on first device.
func (s *service) SetPIN(ctx context.Context, businessID uuid.UUID, in PinInput) httpx.ServiceResult[struct{}] {
	uid, err := uuid.Parse(in.UserID)
	if err != nil || len(in.PIN) < 4 {
		return failFields[struct{}](CodeValidation, map[string]string{"pin": "a 4–6 digit PIN is required"})
	}
	if _, found, err := s.repo.GetUser(ctx, businessID, uid); err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("get user: " + err.Error()))
	} else if !found {
		return fail[struct{}](CodeUserNotFound)
	}
	hash, err := auth.HashSecret(in.PIN)
	if err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("hash pin: " + err.Error()))
	}
	if err := s.repo.SetPinHash(ctx, uid, hash); err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("set pin: " + err.Error()))
	}
	return httpx.Ok(struct{}{}, CodePinOK)
}

// VerifyPIN checks a PIN, bumping the failure counter and locking at the cap. A locked credential
// returns pin-locked until a manager unlocks it.
func (s *service) VerifyPIN(ctx context.Context, businessID uuid.UUID, in PinInput) httpx.ServiceResult[UserView] {
	uid, err := uuid.Parse(in.UserID)
	if err != nil {
		return failFields[UserView](CodeValidation, map[string]string{"userId": "required"})
	}
	user, found, err := s.repo.GetUser(ctx, businessID, uid)
	if err != nil {
		return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("get user: " + err.Error()))
	}
	if !found {
		return fail[UserView](CodeUserNotFound)
	}
	cred, found, err := s.repo.GetCredentials(ctx, uid)
	if err != nil {
		return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("get cred: " + err.Error()))
	}
	if !found || cred.PinHash == nil {
		return fail[UserView](CodePinWrong)
	}
	if cred.PinLocked {
		return fail[UserView](CodePinLocked)
	}
	if !auth.VerifySecret(in.PIN, *cred.PinHash) {
		_, locked, berr := s.repo.BumpPinFail(ctx, uid)
		if berr != nil {
			return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("bump pin: " + berr.Error()))
		}
		if locked {
			return fail[UserView](CodePinLocked)
		}
		return fail[UserView](CodePinWrong)
	}
	if err := s.repo.UnlockPin(ctx, uid); err != nil {
		return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("reset pin fails: " + err.Error()))
	}
	perms, _ := s.PermissionsFor(ctx, businessID, uid)
	return httpx.Ok(toUserView(user, perms, s.roleNameFor(ctx, businessID, user)), CodePinOK)
}

// =========================================================================================
// Roles (RFC §5e): list the permission catalogue, create a custom role, update its permissions.
// =========================================================================================

func (s *service) ListRoles(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]RoleView] {
	rows, err := s.repo.ListRoles(ctx, businessID)
	if err != nil {
		return httpx.Err[[]RoleView](httpx.NewFailure(CodePersist).WithDiagnostic("list roles: " + err.Error()))
	}
	out := make([]RoleView, 0, len(rows))
	for _, r := range rows {
		out = append(out, toRoleView(r))
	}
	return httpx.Ok(out, CodeMe)
}

func (s *service) CreateRole(ctx context.Context, businessID uuid.UUID, in RoleInput) httpx.ServiceResult[RoleView] {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return failFields[RoleView](CodeValidation, map[string]string{"name": "required"})
	}
	perms := sanitizePerms(in.Permissions)
	if in.Actor != nil && !access.CanGrant(in.Actor.Set, toPerms(perms)...) { // D22-28
		return httpx.Err[RoleView](httpx.NewFailure(access.CodeEscalation))
	}
	apps, af := resolveRoleApps(in.Apps, perms)
	if af != nil {
		return httpx.Err[RoleView](*af)
	}
	count, err := s.repo.CountCustomRoles(ctx, businessID)
	if err != nil {
		return httpx.Err[RoleView](httpx.NewFailure(CodePersist).WithDiagnostic("count roles: " + err.Error()))
	}
	if int(count) >= s.maxRoles {
		return fail[RoleView](CodeRoleLimit)
	}
	// Plan limit (D22-10, F-012): a plan with room for N custom roles blocks the N+1th. Existing roles stay.
	if s.seats != nil {
		if limit, lerr := s.seats.LimitFor(ctx, businessID, "custom_roles"); lerr == nil && limit >= 0 && count >= limit {
			return httpx.Err[RoleView](httpx.NewFailure(access.CodeSeatLimit))
		}
	}
	row, err := s.repo.CreateRole(ctx, businessID, name, "custom", perms, in.BranchOnly, trimPtr(in.Description), apps)
	if err != nil {
		return httpx.Err[RoleView](httpx.NewFailure(CodePersist).WithDiagnostic("create role: " + err.Error()))
	}
	return httpx.Ok(toRoleView(row), CodeRoleSaved)
}

// =========================================================================================
// Staff (FLAG-01): the owner adds a staff member tied to a role. There is no password — login is
// OTP-by-email for staff exactly as for the owner, so creating the user row (with their email) is
// the whole "invite": the staff member signs in by requesting an OTP at that address. The staff
// member is NOT assigned the immutable owner role, and their email must be globally unique (same
// rule as signup). We emit EventStaffCreated in the same tx so the worker can send the welcome/
// "you've been added to <business>" email that acts as the invitation.
// =========================================================================================

// resolveBranchSet turns the invite's branchIds (#11) into a validated, deduped set of branch UUIDs,
// always folding in the home branch so a staffer can never be scoped away from their primary branch.
// It rejects a parse-bad id (CodeValidation) or any id that isn't a branch of this business
// (CodeBranchNotFound) before any write. An empty request resolves to the home branch alone (or an
// empty set when there is no home branch — meaning "all branches", the token's existing default).
func (s *service) resolveBranchSet(ctx context.Context, businessID uuid.UUID, home *uuid.UUID, raw []string) ([]uuid.UUID, *httpx.Failure) {
	seen := map[uuid.UUID]bool{}
	var set []uuid.UUID
	add := func(id uuid.UUID) {
		if !seen[id] {
			seen[id] = true
			set = append(set, id)
		}
	}
	if home != nil {
		add(*home)
	}
	for _, r := range raw {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		id, err := uuid.Parse(r)
		if err != nil {
			f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{"branchIds": "invalid branch id"})
			return nil, &f
		}
		add(id)
	}
	if len(set) == 0 {
		return nil, nil
	}
	// Tenant scope: every id must be a branch of THIS business (the FK alone would allow another
	// tenant's branch). One count comparison rejects any unknown/foreign id.
	n, err := s.repo.CountBranchesInBusiness(ctx, businessID, set)
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("count branches: " + err.Error())
		return nil, &f
	}
	if n != len(set) {
		f := httpx.NewFailure(CodeBranchNotFound)
		return nil, &f
	}
	return set, nil
}

// branchIDStrings maps a branch-id set to JSON strings; always returns a non-nil slice so the wire
// shape is [] not null.
func branchIDStrings(ids []uuid.UUID) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, id.String())
	}
	return out
}

// CreateStaff adds a staff user under businessID, assigned to roleID, optionally homed to a branch.
func (s *service) CreateStaff(ctx context.Context, businessID uuid.UUID, in StaffInput) httpx.ServiceResult[UserView] {
	name := strings.TrimSpace(in.Name)
	email := strings.TrimSpace(strings.ToLower(in.Email))
	if name == "" {
		return failFields[UserView](CodeValidation, map[string]string{"name": "required"})
	}
	if !validEmail(email) {
		return failFields[UserView](CodeValidation, map[string]string{"email": "a valid email is required"})
	}
	roleID, err := uuid.Parse(strings.TrimSpace(in.RoleID))
	if err != nil {
		return failFields[UserView](CodeValidation, map[string]string{"roleId": "a valid roleId is required"})
	}

	// The role must exist AND belong to this business (tenant scope), and must not be the owner role —
	// staff are never owners.
	role, found, err := s.repo.GetRole(ctx, businessID, roleID)
	if err != nil {
		return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("get role: " + err.Error()))
	}
	if !found {
		return fail[UserView](CodeRoleNotFound)
	}
	if role.Kind == "owner" {
		return fail[UserView](CodeCannotAssignOwner)
	}
	// Plan seats (D22-10/16): computed here, enforced INSIDE the transaction under a per-restaurant lock.
	seatIDs := []uuid.UUID{roleID}
	for _, v := range in.RoleIDs {
		if id, perr := uuid.Parse(strings.TrimSpace(v)); perr == nil {
			seatIDs = append(seatIDs, id)
		}
	}

	// Home branch. Parsed if given; the users.home_branch_id FK (REFERENCES branches) enforces that
	// it is a real branch at write time, so a bad id surfaces as a persist failure from the FK.
	//
	// GAP 12: when the invite omits a branch — which the real invite UI always does today, since it
	// has no branch field — default to the business's default ("Main") branch rather than leaving
	// home_branch_id NULL. A NULL home branch silently breaks every branch-scoped staff screen (the
	// kitchen board, all waiter screens), because those screens no-op without a branch id and there
	// is no PATCH to set one after the fact. Every business has exactly one branch today (multi-branch
	// isn't built), so the default is unambiguous. A later multi-branch world keeps the explicit-id
	// path and adds a move-staff PATCH (UpdateStaff) for reassignment.
	var homeBranch *uuid.UUID
	if hb := strings.TrimSpace(in.HomeBranchID); hb != "" {
		bid, perr := uuid.Parse(hb)
		if perr != nil {
			return failFields[UserView](CodeValidation, map[string]string{"homeBranchId": "invalid"})
		}
		homeBranch = &bid
	} else if def, ok, derr := s.repo.GetDefaultBranch(ctx, businessID); derr != nil {
		return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("default branch: " + derr.Error()))
	} else if ok {
		bid := def.ID
		homeBranch = &bid
	}

	// #11: validate the branch visibility set up front (before any write), folding in the home branch.
	branchSet, bf := s.resolveBranchSet(ctx, businessID, homeBranch, in.BranchIDs)
	if bf != nil {
		return httpx.Err[UserView](*bf)
	}

	// Sprint 021 (D13): inviting a known email LINKS the existing identity + adds a membership — it does
	// not reject. The only thing we must prevent is adding the SAME person to the SAME role in the SAME
	// business twice (a duplicate membership). An identity may legitimately be staff in many businesses,
	// and (D1) hold several distinct roles in one business.
	var phone *string
	if p := strings.TrimSpace(in.Phone); p != "" {
		phone = &p
	}

	var (
		created        UserRow
		identityLinked bool // true ⇒ the email already had an identity (send a "you were added" notice, D13)
	)
	var seatLim map[string]int64
	if s.seats != nil {
		seatLim = s.seatLimitMap(ctx, businessID)
	}
	err = s.repo.Tx(ctx, func(r Repository) error {
		if s.seats != nil {
			if lerr := r.LockSeats(ctx, businessID); lerr != nil {
				return fmt.Errorf("lock seats: %w", lerr)
			}
			// The checks run on THIS transaction's connection: opening a second pool connection while the lock is
			// held starves the pool under load (QA found 20 parallel invites hanging for 20 s each).
			s2 := *s
			s2.repo = r
			s2.seatLim = seatLim
			if want, wantOwner, perr := s2.prospectiveSet(ctx, businessID, seatIDs, nil, nil); perr == nil {
				if f := s2.checkSeats(ctx, businessID, uuid.Nil, want, wantOwner); f != nil {
					return &seatRefusal{f: *f}
				}
			}
		}
		// Find-or-link the person. created=false means an existing identity was linked.
		ident, createdIdentity, ierr := r.FindOrCreateIdentity(ctx, email, name, phone)
		if ierr != nil {
			return fmt.Errorf("find-or-create identity: %w", ierr)
		}
		identityLinked = !createdIdentity
		// Reject only a true duplicate: this identity already holds THIS role in THIS business.
		if dup, found, derr := r.FindMembershipWithRole(ctx, ident.ID, businessID, roleID); derr != nil {
			return fmt.Errorf("check duplicate membership: %w", derr)
		} else if found {
			_ = dup
			return errDuplicateMembership
		}
		rid := roleID
		u, cerr := r.CreateUser(ctx, NewUser{
			BusinessID: businessID, IdentityID: ident.ID, Name: name, Email: &email, Phone: phone,
			RoleID: &rid, HomeBranchID: homeBranch,
		})
		if cerr != nil {
			return fmt.Errorf("create staff user: %w", cerr)
		}
		created = u
		// Credentials are the identity's (sprint 021). For a brand-new invited identity this seeds the row;
		// a linked existing identity keeps its credentials untouched (COALESCE upsert, no PIN passed).
		if cerr := r.UpsertCredentialsByIdentity(ctx, ident.ID, nil, nil); cerr != nil {
			return fmt.Errorf("create staff credentials: %w", cerr)
		}
		// #11: persist the branch visibility set (empty set left unwritten ⇒ all branches).
		if len(branchSet) > 0 {
			if berr := r.SetUserBranches(ctx, u.ID, branchSet); berr != nil {
				return fmt.Errorf("set staff branches: %w", berr)
			}
		}
		bid := businessID
		var brID *uuid.UUID = homeBranch
		// `linked` tells the worker which email to send: a linked existing identity gets a "you were added
		// to <business>" notice (D13 — no acceptance flow), a brand-new one the normal invite.
		if eerr := r.Enqueue(ctx, EventStaffCreated, &bid, brID, map[string]any{
			"businessId": businessID.String(),
			"userId":     u.ID.String(),
			"identityId": ident.ID.String(),
			"name":       u.Name,
			"email":      email,
			"roleId":     roleID.String(),
			"roleName":   role.Name,
			"linked":     identityLinked,
		}); eerr != nil {
			return fmt.Errorf("enqueue staff.created: %w", eerr)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, errDuplicateMembership) {
			return fail[UserView](CodeStaffAlreadyInRole)
		}
		var sr *seatRefusal
		if errors.As(err, &sr) {
			return httpx.Err[UserView](sr.f)
		}
		return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic(err.Error()))
	}

	perms, _ := s.PermissionsFor(ctx, businessID, created.ID)
	view := toUserView(created, perms, role.Name)
	view.BranchIDs = branchIDStrings(branchSet)
	return httpx.Ok(view, CodeStaffSaved)
}

// UpdateStaff reassigns or corrects a staff member (GAP 12): PATCH /owner/staff/:id. It can change
// the home branch (the real reason this exists — an invite can't set one and CreateStaff defaults it,
// so this is how an owner moves a teammate to another branch or fixes a wrong one), the role, the
// name, or the phone. Only fields the caller sends are applied. The target must be an existing
// non-owner user in this business; a role, if given, must belong to the business and not be the owner
// role (staff are never owners).
func (s *service) UpdateStaff(ctx context.Context, businessID, userID uuid.UUID, in StaffUpdateInput) httpx.ServiceResult[UserView] {
	// A change that can add a Kitchen/Waiter seat runs under the per-restaurant seat lock, so the seat check
	// and the write are one serialized step (two parallel edits cannot both take the last seat).
	if s.seats != nil && (in.RoleID != nil || in.RoleIDs != nil || in.Extras != nil || in.Removals != nil) {
		var out httpx.ServiceResult[UserView]
		lim := s.seatLimitMap(ctx, businessID)
		if err := s.repo.Tx(ctx, func(r Repository) error {
			if lerr := r.LockSeats(ctx, businessID); lerr != nil {
				return lerr
			}
			s2 := *s
			s2.repo = r
			s2.seatLim = lim
			out = s2.updateStaff(ctx, businessID, userID, in)
			return nil
		}); err != nil {
			return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("seat lock: " + err.Error()))
		}
		return out
	}
	return s.updateStaff(ctx, businessID, userID, in)
}

func (s *service) updateStaff(ctx context.Context, businessID, userID uuid.UUID, in StaffUpdateInput) httpx.ServiceResult[UserView] {
	// Target must exist, be in this business, and not be the owner.
	target, found, err := s.repo.GetUser(ctx, businessID, userID)
	if err != nil {
		return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("get user: " + err.Error()))
	}
	if !found {
		return fail[UserView](CodeUserNotFound)
	}
	if target.RoleID.Valid {
		if r, ok, _ := s.repo.GetRole(ctx, businessID, uuid.UUID(target.RoleID.Bytes)); ok && r.Kind == "owner" {
			return fail[UserView](CodeCannotAssignOwner) // the owner is not editable as staff
		}
	}

	if f := s.authorizeAccessChange(ctx, businessID, target, in); f != nil {
		return httpx.Err[UserView](*f)
	}
	if f := s.checkSeatsOnUpdate(ctx, businessID, target, in); f != nil {
		return httpx.Err[UserView](*f)
	}
	patch := StaffPatch{}

	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" {
			return failFields[UserView](CodeValidation, map[string]string{"name": "cannot be blank"})
		}
		patch.Name = &n
	}
	if in.Phone != nil {
		p := strings.TrimSpace(*in.Phone)
		patch.Phone = &p
	}
	if in.RoleID != nil {
		rid, perr := uuid.Parse(strings.TrimSpace(*in.RoleID))
		if perr != nil {
			return failFields[UserView](CodeValidation, map[string]string{"roleId": "a valid roleId is required"})
		}
		role, ok, rerr := s.repo.GetRole(ctx, businessID, rid)
		if rerr != nil {
			return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("get role: " + rerr.Error()))
		}
		if !ok {
			return fail[UserView](CodeRoleNotFound)
		}
		if role.Kind == "owner" {
			return fail[UserView](CodeCannotAssignOwner)
		}
		patch.RoleID = &rid
	}
	if in.HomeBranchID != nil {
		// A real branch id is required if the field is sent; the FK enforces it belongs to a real
		// branch at write time (same reasoning as CreateStaff — identity doesn't reach into the
		// business module to pre-check). Blank is rejected rather than treated as "clear", because a
		// staff member with no home branch can't see any branch-scoped screen (the bug GAP 12 fixes).
		hb := strings.TrimSpace(*in.HomeBranchID)
		if hb == "" {
			return failFields[UserView](CodeValidation, map[string]string{"homeBranchId": "a valid homeBranchId is required"})
		}
		bid, perr := uuid.Parse(hb)
		if perr != nil {
			return failFields[UserView](CodeValidation, map[string]string{"homeBranchId": "invalid"})
		}
		patch.HomeBranchID = &bid
	}
	if in.Active != nil {
		// #7: map the boolean to the users.status CHECK value. Disabling keeps the row + role but
		// blocks sign-in; the owner guard above already prevents disabling the owner.
		st := "disabled"
		if *in.Active {
			st = "active"
		}
		patch.Status = &st
	}

	// #11: resolve the replacement branch set up front (before the write) when the caller sent one.
	// The effective home branch is the new one if being changed, else the existing one — it's always
	// folded into the set so a staffer keeps visibility of their own primary branch.
	var newBranchSet []uuid.UUID
	replaceBranches := in.BranchIDs != nil
	if replaceBranches {
		effHome := patch.HomeBranchID
		if effHome == nil && target.HomeBranchID.Valid {
			id := uuid.UUID(target.HomeBranchID.Bytes)
			effHome = &id
		}
		set, bf := s.resolveBranchSet(ctx, businessID, effHome, *in.BranchIDs)
		if bf != nil {
			return httpx.Err[UserView](*bf)
		}
		newBranchSet = set
	}

	updated, ok, err := s.repo.UpdateStaff(ctx, businessID, userID, patch)
	if err != nil {
		return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("update staff: " + err.Error()))
	}
	if !ok {
		return fail[UserView](CodeUserNotFound)
	}

	if f := s.applyAccessChange(ctx, businessID, updated.ID, in); f != nil {
		return httpx.Err[UserView](*f)
	}
	if replaceBranches {
		if berr := s.repo.SetUserBranches(ctx, updated.ID, newBranchSet); berr != nil {
			return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("set staff branches: " + berr.Error()))
		}
	}

	perms, _ := s.PermissionsFor(ctx, businessID, updated.ID)
	view := toUserView(updated, perms, s.roleNameFor(ctx, businessID, updated))
	s.decorateAccess(ctx, &view, updated)
	// Reflect the current branch set: the just-written one, or the stored one when branches weren't
	// part of this patch.
	if replaceBranches {
		view.BranchIDs = branchIDStrings(newBranchSet)
	} else if ids, lerr := s.repo.ListUserBranches(ctx, updated.ID); lerr == nil {
		view.BranchIDs = branchIDStrings(ids)
	}
	return httpx.Ok(view, CodeStaffUpdated)
}

// RemoveStaff hard-deletes a staff member (#7), tenant-scoped. The owner is never removable this way
// (same guard as UpdateStaff). Credentials + sessions cascade via FK. A member not in this business
// is a 404, not a silent success. Prefer disabling (UpdateStaff active:false) when the intent is to
// revoke access but keep history — the owner-facing UI offers both; this is the permanent one.
func (s *service) RemoveStaff(ctx context.Context, businessID, userID uuid.UUID) httpx.ServiceResult[struct{}] {
	target, found, err := s.repo.GetUser(ctx, businessID, userID)
	if err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("get user: " + err.Error()))
	}
	if !found {
		return fail[struct{}](CodeUserNotFound)
	}
	if target.RoleID.Valid {
		if r, ok, _ := s.repo.GetRole(ctx, businessID, uuid.UUID(target.RoleID.Bytes)); ok && r.Kind == "owner" {
			return fail[struct{}](CodeCannotAssignOwner) // the owner is not a removable staff row
		}
	}
	affected, err := s.repo.DeleteStaff(ctx, businessID, userID)
	if err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("delete staff: " + err.Error()))
	}
	if affected == 0 {
		return fail[struct{}](CodeUserNotFound)
	}
	return httpx.Ok(struct{}{}, CodeStaffRemoved)
}

// ListStaff returns the business's non-owner users (the staff roster). The owner themselves is
// excluded so the Staff screen shows only invited staff, matching the frontend's model.
func (s *service) ListStaff(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]UserView] {
	rows, err := s.repo.ListUsers(ctx, businessID)
	if err != nil {
		return httpx.Err[[]UserView](httpx.NewFailure(CodePersist).WithDiagnostic("list users: " + err.Error()))
	}
	out := make([]UserView, 0, len(rows))
	ids := make([]uuid.UUID, 0, len(rows))
	for _, u := range rows {
		perms, _ := s.PermissionsFor(ctx, businessID, u.ID)
		// Resolve the role once: skip the owner (the roster is staff only) and reuse its name for the view.
		roleName := ""
		if u.RoleID.Valid {
			if role, ok, _ := s.repo.GetRole(ctx, businessID, uuid.UUID(u.RoleID.Bytes)); ok {
				if role.Kind == "owner" {
					continue
				}
				roleName = role.Name
			}
		}
		out = append(out, toUserView(u, perms, roleName))
		ids = append(ids, u.ID)
	}
	// #11: attach each staffer's branch visibility set in one round-trip (empty ⇒ all branches).
	if len(ids) > 0 {
		if sets, berr := s.repo.ListUserBranchesForUsers(ctx, ids); berr == nil {
			for i := range out {
				out[i].BranchIDs = branchIDStrings(sets[ids[i]])
			}
		}
	}
	return httpx.Ok(out, CodeStaffList)
}

// UpdateRole edits a custom role's permissions AND its name/branchOnly (FLAG-20): the PATCH body's
// name and branchOnly were previously bound but silently dropped. A blank name leaves the stored
// name untouched (the SQL NULLIFs it), so a permissions-only update still works. The owner role is
// immutable.
func (s *service) UpdateRole(ctx context.Context, businessID, roleID uuid.UUID, in RoleInput) httpx.ServiceResult[RoleView] {
	role, found, err := s.repo.GetRole(ctx, businessID, roleID)
	if err != nil {
		return httpx.Err[RoleView](httpx.NewFailure(CodePersist).WithDiagnostic("get role: " + err.Error()))
	}
	if !found {
		return fail[RoleView](CodeUserNotFound)
	}
	// The owner role is immutable (holds every permission), and the seeded built-in presets (FLAG-25)
	// are immutable too — they're the "can't be changed" roles in the UI. Editing a preset means
	// cloning it into a custom role, not mutating the shared baseline.
	if role.Kind == "owner" { // the Owner role is fixed; built-in roles are editable with Reset to default (D22-14)
		return fail[RoleView](CodeRoleLimit)
	}
	perms := sanitizePerms(in.Permissions)
	if in.Actor != nil && !access.CanGrant(in.Actor.Set, toPerms(perms)...) { // D22-28
		return httpx.Err[RoleView](httpx.NewFailure(access.CodeEscalation))
	}
	apps := role.Apps // an update that doesn't mention apps keeps what the role already had
	if in.Apps != nil {
		var af *httpx.Failure
		if apps, af = resolveRoleApps(in.Apps, perms); af != nil {
			return httpx.Err[RoleView](*af)
		}
	}
	row, err := s.repo.UpdateRole(ctx, businessID, roleID, strings.TrimSpace(in.Name), perms, in.BranchOnly, trimPtr(in.Description), apps)
	if err != nil {
		return httpx.Err[RoleView](httpx.NewFailure(CodePersist).WithDiagnostic("update role: " + err.Error()))
	}
	return httpx.Ok(toRoleView(row), CodeRoleSaved)
}

// =========================================================================================
// Cross-module seam methods (the Service interface).
// =========================================================================================

func (s *service) ResolveTableToken(ctx context.Context, token string) httpx.ServiceResult[GuestScope] {
	token = strings.TrimSpace(token)
	if token == "" {
		return fail[GuestScope](CodeValidation)
	}
	row, found, err := s.repo.ResolveTableToken(ctx, token)
	if err != nil {
		return httpx.Err[GuestScope](httpx.NewFailure(CodePersist).WithDiagnostic("resolve token: " + err.Error()))
	}
	if !found || !row.Active {
		return fail[GuestScope](CodeUserNotFound)
	}
	return httpx.Ok(GuestScope{
		BusinessID: row.BusinessID,
		BranchID:   row.BranchID,
		TableID:    row.TableID,
		Token:      row.Token,
	}, CodeMe)
}

func (s *service) GetUser(ctx context.Context, businessID, userID uuid.UUID) httpx.ServiceResult[UserView] {
	user, found, err := s.repo.GetUser(ctx, businessID, userID)
	if err != nil {
		return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("get user: " + err.Error()))
	}
	if !found {
		return fail[UserView](CodeUserNotFound)
	}
	perms, err := s.PermissionsFor(ctx, businessID, userID)
	if err != nil {
		return httpx.Err[UserView](httpx.NewFailure(CodePersist).WithDiagnostic("perms: " + err.Error()))
	}
	view := toUserView(user, perms, s.roleNameFor(ctx, businessID, user))
	if ids, lerr := s.repo.ListUserBranches(ctx, userID); lerr == nil { // #11: attach branch set
		view.BranchIDs = branchIDStrings(ids)
	}
	return httpx.Ok(view, CodeMe)
}

// PermissionsFor resolves the effective permission keys for a membership (sprint 022): the union of its
// roles (by reference), plus per-person extras, minus per-person removals, plus the baseline, with the
// owner floor on an Owner. A membership with no role still gets the baseline.
func (s *service) PermissionsFor(ctx context.Context, businessID, userID uuid.UUID) ([]string, error) {
	set, _, err := s.ResolveAccess(ctx, businessID, userID)
	if err != nil {
		return nil, err
	}
	return templates.Strings(set.Perms()), nil
}

// ResolveAccess computes the membership's permission set and whether it is an Owner.
func (s *service) ResolveAccess(ctx context.Context, businessID, userID uuid.UUID) (access.Set, bool, error) {
	_, found, err := s.repo.GetUser(ctx, businessID, userID)
	if err != nil {
		return access.Set{}, false, err
	}
	if !found {
		return access.Set{}, false, nil
	}
	ids, err := s.repo.MembershipRoleIDs(ctx, userID)
	if err != nil {
		return access.Set{}, false, err
	}
	var (
		asg   access.Assignment
		owner bool
	)
	for _, id := range ids {
		role, ok, rerr := s.repo.GetRole(ctx, businessID, id)
		if rerr != nil {
			return access.Set{}, false, rerr
		}
		if !ok {
			continue
		}
		if role.Kind == "owner" {
			owner = true
		}
		ps := make([]catalogue.Perm, 0, len(role.Permissions))
		for _, k := range role.Permissions {
			if _, known := catalogue.Get(catalogue.Perm(k)); known {
				ps = append(ps, catalogue.Perm(k))
			}
		}
		asg.Roles = append(asg.Roles, ps)
	}
	grants, err := s.repo.MembershipGrants(ctx, userID)
	if err != nil {
		return access.Set{}, false, err
	}
	for _, g := range grants {
		if g.Effect == "revoke" {
			asg.Removals = append(asg.Removals, catalogue.Perm(g.Permission))
		} else {
			asg.Extras = append(asg.Extras, catalogue.Perm(g.Permission))
		}
	}
	return access.Resolve(asg, access.ResolveOpts{Owner: owner}), owner, nil
}

// roleNameFor returns the display name of a user's role ("Owner"/"Manager"/"Kitchen"/… — the stored
// role name; the owner role is seeded as "Owner"), or "" if the user has no role. Staff audiences
// are all aud:staff and the JWT carries permissions, not a role name, so clients that need to route
// by role (e.g. Kitchen vs Waiter landing page) read UserView.roleName rather than reverse-engineer
// it from the permission set — which is fragile once two roles share a permission (flagged-kitchen
// GAP 1/4: Kitchen gained table-calls, so the old "sold-out && !table-calls ⇒ Kitchen" heuristic
// no longer distinguishes them).
func (s *service) roleNameFor(ctx context.Context, businessID uuid.UUID, u UserRow) string {
	if !u.RoleID.Valid {
		return ""
	}
	role, found, err := s.repo.GetRole(ctx, businessID, uuid.UUID(u.RoleID.Bytes))
	if err != nil || !found {
		return ""
	}
	return role.Name
}

// =========================================================================================
// internal helpers
// =========================================================================================

// mintSession creates a refresh session row and mints the access+refresh pair for a user. dev
// carries the login's device label + IP (owner gap d); both are best-effort — geo resolution and a
// blank label never fail or slow a login (geo errors are logged and dropped, location falls to nil).
func (s *service) mintSession(ctx context.Context, user UserRow, businessID uuid.UUID, perms []string, branchScope, aud string, dev DeviceInfo) (auth.TokenPair, *httpx.Failure) {
	raw, hash := auth.NewRefreshToken()
	exp := time.Now().Add(s.issuer.RefreshTTL())
	label := blankToNil(dev.Label)
	ip := blankToNil(dev.IP)
	var location *string
	if dev.IP != "" {
		// Geo is best-effort enrichment: a lookup error must never fail or slow a login, so a failed
		// or empty resolution simply leaves location nil (the UI then shows device + time only).
		if loc, gerr := s.geo.Lookup(ctx, dev.IP); gerr == nil && loc != "" {
			location = &loc
		}
	}
	sess, err := s.repo.CreateSession(ctx, NewSession{
		UserID:      user.ID,
		BusinessID:  businessID,
		DeviceLabel: label,
		IP:          ip,
		Location:    location,
		RefreshHash: hash,
		ExpiresAt:   exp,
	})
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("create session: " + err.Error())
		return auth.TokenPair{}, &f
	}
	// #8: stamp last activity on every token mint (login + refresh). Best-effort — a failure here
	// must never fail the sign-in, so the error is deliberately ignored (the Staff "Last active"
	// column simply keeps its previous value).
	_ = s.repo.TouchLastSeen(ctx, user.ID)
	// New-sign-in security email (06): owner audience only, best-effort, outside the tx. The email
	// dedupes per (business + device label), so the same device does not re-alert on every login.
	if s.signInEvent != nil && aud == auth.AudOwner {
		loc := ""
		if location != nil {
			loc = *location
		}
		s.signInEvent(ctx, businessID, EventNewSignIn, map[string]any{
			"businessId": businessID.String(),
			"userEmail":  user.Email,
			"userName":   user.Name,
			"device":     dev.Label,
			"location":   loc,
			"signInTime": time.Now().Format("2 Jan, 3:04pm"),
		})
	}
	access, accessExp, err := s.mintAccess(user, businessID, perms, branchScope, aud, sess.ID.String())
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("mint access: " + err.Error())
		return auth.TokenPair{}, &f
	}
	return auth.TokenPair{Access: access, Refresh: raw, AccessExp: accessExp, RefreshExp: exp}, nil
}

func (s *service) mintAccess(user UserRow, businessID uuid.UUID, perms []string, branchScope, aud, sid string) (string, time.Time, error) {
	claims := auth.Claims{
		UserID:      user.ID,
		BusinessID:  businessID,
		PermBits:    encodePerms(perms),
		CatVer:      catalogue.Version(),
		BranchScope: branchScope,
		Audience:    aud,
		SessionID:   sid,
	}
	if user.RoleID.Valid {
		claims.RoleID = uuid.UUID(user.RoleID.Bytes).String()
	}
	return s.issuer.Mint(claims)
}

// audienceFor stamps the token audience from the user's ROLE KIND, never from how many permissions
// the role happens to hold (BUG-07). Only a user attached to an owner-kind role is minted aud=owner;
// a staff member granted all 14 permissions stays aud=staff and never passes RequireOwner() gates.
// A lookup error or a user with no/foreign role defaults to the least-privileged staff audience.
func (s *service) audienceFor(ctx context.Context, user UserRow) string {
	if !user.RoleID.Valid {
		return auth.AudStaff
	}
	role, found, err := s.repo.GetRole(ctx, user.BusinessID, uuid.UUID(user.RoleID.Bytes))
	if err != nil || !found {
		return auth.AudStaff
	}
	if role.Kind == "owner" {
		return auth.AudOwner
	}
	return auth.AudStaff
}

// sanitizePerms drops any permission string not in the catalogue (defends against a client
// sending an invented permission). Order-preserving, de-duplicated.
func sanitizePerms(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	add := func(p string) {
		if cp, ok := catalogue.Get(catalogue.Perm(p)); ok && cp.Grantable && businessRealm(cp) && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range in {
		if ks, ok := templates.Legacy(p); ok { // an old-style name from a not-yet-updated client expands
			for _, k := range ks {
				add(string(k))
			}
			continue
		}
		add(p)
	}
	return out
}

// businessRealm reports whether a catalogue permission belongs to the restaurant realm (operator and
// partner permissions are never stored on a restaurant role).
func businessRealm(cp catalogue.Permission) bool {
	switch cp.Domain {
	case "admin", "partner", "plat", // other realms
		"guest", "public", "system", "onboarding": // not held by anyone inside a restaurant (guests, the public, webhooks, sign-up wizard)
		return false
	}
	return true
}

// compile-time: *service satisfies the cross-module Service interface.
var _ Service = (*service)(nil)

// encodePerms packs permission keys into the token bitset; unknown keys are dropped.
func encodePerms(perms []string) string {
	ps := make([]catalogue.Perm, 0, len(perms))
	for _, k := range perms {
		ps = append(ps, catalogue.Perm(k))
	}
	return access.NewSet(ps...).Encode()
}

// seatRefusal carries a plan-seat refusal out of a transaction callback.
type seatRefusal struct{ f httpx.Failure }

func (e *seatRefusal) Error() string { return "seat limit: " + e.f.Code.Identity }
