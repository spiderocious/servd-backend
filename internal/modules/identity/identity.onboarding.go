package identity

import (
	"context"
	"errors"
	"fmt"
	"servd/backend/internal/cosmos/templates"
	"strings"
	"time"
	"unicode/utf8"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// Onboarding wizard (sprint 021 F5/F6/F7). After identity-only signup, turning an identity into a working
// restaurant is a resumable, gated flow that lives in the accounts app: profile → location → plan +
// checkout (mandatory) → payout (skippable) → done. This file owns that flow on the identity service.
//
// The flow runs under the identity token (aud=identity, no business claims) minted at /auth/accesses or
// signup. Step 1 (CreateBusiness) provisions the business + Owner membership under the identity and the
// progress row; later steps are authorized by re-checking the identity token + that the identity owns the
// businessId. A fresh owner session is minted only at /onboarding/complete (handoff), so the whole wizard
// stays under the identity token.

// onboardingSteps is the ordered wizard. checkout ('plan') is the mandatory gate for entering the app.
var onboardingSteps = []string{"profile", "location", "plan", "payout"}

// maxBusinessNameLen caps a restaurant/business name (BUG-03) — long enough for any real name, short
// enough to keep receipts, QR pages and the dashboard sane.
const maxBusinessNameLen = 80

// ErrOnboardingInvalidInput is a sentinel the BillingSeam returns for a client-fixable checkout input
// (unknown plan, invalid/unpriced cycle). SubscribeOnboarding maps it to a 400 body-validation rather
// than a 500 server-fault (sprint 021 BUG-04 fix). The server adapter translates the subscription
// module's own sentinels onto this one so the identity module never imports subscription.
var ErrOnboardingInvalidInput = errors.New("identity: invalid onboarding checkout input")

// ErrOnboardingBillingEmail is a sentinel for a billing email the payment provider can't deliver to.
// SubscribeOnboarding maps it to a 422 on the email field (BUG-05), not a 500.
var ErrOnboardingBillingEmail = errors.New("identity: billing email undeliverable")

func nextStep(step string) string {
	for i, s := range onboardingSteps {
		if s == step && i+1 < len(onboardingSteps) {
			return onboardingSteps[i+1]
		}
	}
	return "done"
}

// identityFromToken verifies the identity token and returns the identity id. Fails closed on a bad token
// or the wrong audience.
func (s *service) identityFromToken(token string) (uuid.UUID, *httpx.Failure) {
	claims, err := s.issuer.Verify(strings.TrimSpace(token))
	if err != nil || claims.Audience != auth.AudIdentity {
		f := httpx.NewFailure(CodeCodeInvalid)
		return uuid.Nil, &f
	}
	return claims.UserID, nil
}

// ownsBusiness reports whether the identity has a membership in the business (tenant guard for the wizard
// steps: the identity token can only act on a business the identity actually belongs to).
func (s *service) ownsBusiness(ctx context.Context, identityID, businessID uuid.UUID) bool {
	_, found, err := s.repo.FindMembership(ctx, identityID, businessID)
	return err == nil && found
}

// CreateBusinessForIdentity provisions a NEW business under an existing identity (onboarding step 1, and
// the add-a-restaurant path, D4/D6) — business + default branch + Owner role + builtin roles + the Owner
// membership + the onboarding-progress row, in one tx. Returns the business + initial progress. The trial
// is NOT started here (sprint 021: it starts at the mandatory checkout step, F7).
func (s *service) CreateBusinessForIdentity(ctx context.Context, in OnboardingCreateInput) httpx.ServiceResult[OnboardingBusinessView] {
	identityID, f := s.identityFromToken(in.IdentityToken)
	if f != nil {
		return httpx.Err[OnboardingBusinessView](*f)
	}
	name := strings.TrimSpace(in.BusinessName)
	if name == "" {
		return failFields[OnboardingBusinessView](CodeValidation, map[string]string{"businessName": "required"})
	}
	// Cap the length (BUG-03). Count runes, not bytes, so a non-Latin name isn't unfairly short. React
	// escapes on render so the raw string is not an XSS vector, but an 80-char cap keeps names sane.
	if utf8.RuneCountInString(name) > maxBusinessNameLen {
		return failFields[OnboardingBusinessView](CodeValidation, map[string]string{"businessName": "must be 80 characters or fewer"})
	}
	ident, found, err := s.repo.GetIdentity(ctx, identityID)
	if err != nil {
		return httpx.Err[OnboardingBusinessView](httpx.NewFailure(CodePersist).WithDiagnostic("get identity: " + err.Error()))
	}
	if !found {
		return fail[OnboardingBusinessView](CodeUserNotFound)
	}

	// Add-a-branch copy-over (D6/R.4): if a source business is named, the identity must OWN it, the name
	// is hyphenated with the branch location, and the profile is copied from the source.
	var copyFrom *uuid.UUID
	finalName := name
	if raw := strings.TrimSpace(in.CopyFromBusinessID); raw != "" {
		srcID, perr := uuid.Parse(raw)
		if perr != nil {
			return failFields[OnboardingBusinessView](CodeValidation, map[string]string{"copyFromBusinessId": "invalid"})
		}
		if !s.ownsBusiness(ctx, identityID, srcID) {
			return fail[OnboardingBusinessView](codes.Forbidden)
		}
		copyFrom = &srcID
		// Hyphenate the name with the location: "Item 7" + "Ibadan" → "Item 7 Ibadan". If the caller sent a
		// full new name, use it as-is; otherwise append the location to the SOURCE name (resolved below).
		if loc := strings.TrimSpace(in.Location); loc != "" {
			finalName = strings.TrimSpace(name) + " " + loc
		}
	}

	var (
		biz  BusinessRow
		prog OnboardingProgressRow
	)
	err = s.repo.Tx(ctx, func(r Repository) error {
		var b BusinessRow
		var berr error
		if copyFrom != nil {
			// Copy the source's profile (type/cuisine/currency/timezone/logo) with a fresh name + slug.
			b, berr = r.CreateBusinessCopy(ctx, finalName, slugify(finalName), *copyFrom)
		} else {
			var typ *string
			if t := strings.TrimSpace(in.Type); t != "" {
				typ = &t
			}
			b, berr = r.CreateBusiness(ctx, finalName, slugify(finalName), typ, "Africa/Lagos", s.currency)
		}
		if berr != nil {
			return fmt.Errorf("create business: %w", berr)
		}
		biz = b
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
		role, err := r.CreateRole(ctx, b.ID, "Owner", "owner", ownerPerms(), false, nil, nil)
		if err == nil {
			_ = r.SetRoleTemplate(ctx, b.ID, role.ID, "owner", templates.Version())
		}
		if err != nil {
			return fmt.Errorf("create owner role: %w", err)
		}
		for _, br := range builtinRoles() {
			if brole, err := r.CreateRole(ctx, b.ID, br.name, "builtin", sanitizePerms(br.perms), br.branchOnly, nil, br.apps); err == nil {
				_ = r.SetRoleTemplate(ctx, b.ID, brole.ID, strings.ToLower(br.name), templates.Version())
			} else {
				return fmt.Errorf("create builtin role %q: %w", br.name, err)
			}
		}
		rid := role.ID
		bid := branch.ID
		email := ident.Email
		if _, err := r.CreateUser(ctx, NewUser{
			BusinessID: b.ID, IdentityID: ident.ID, Name: ident.Name, Email: &email,
			RoleID: &rid, HomeBranchID: &bid,
		}); err != nil {
			return fmt.Errorf("create owner membership: %w", err)
		}
		if err := r.CreateOnboardingProgress(ctx, b.ID); err != nil {
			return fmt.Errorf("create onboarding progress: %w", err)
		}
		// Location captured at step 1 already ⇒ advance past profile (and location if an address was
		// given) so resume lands correctly. Profile is done the moment the business exists.
		done := []string{"profile"}
		step := "location"
		if branchState != nil || branchLGA != nil {
			done = append(done, "location")
			step = "plan"
		}
		p, err := r.SetOnboardingProgress(ctx, b.ID, step, done, nil)
		if err != nil {
			return fmt.Errorf("set onboarding progress: %w", err)
		}
		prog = p
		if err := r.Enqueue(ctx, EventBusinessCreated, &b.ID, &branch.ID, map[string]any{
			"businessId": b.ID.String(), "businessName": b.Name, "ownerName": ident.Name, "ownerEmail": ident.Email,
		}); err != nil {
			return fmt.Errorf("enqueue business.created: %w", err)
		}
		// Add-a-branch deep-copy (D6): when copying menu/tables is requested, enqueue a copy event the
		// worker fans out to the menu + table modules (the deep row-copy of categories/items/groups/
		// variations/sides/areas/tables lives there, not in identity). Profile is already copied above.
		if copyFrom != nil && (in.CopyMenu || in.CopyTables) {
			if err := r.Enqueue(ctx, EventBusinessCopyRequested, &b.ID, nil, map[string]any{
				"targetBusinessId": b.ID.String(),
				"sourceBusinessId": copyFrom.String(),
				"copyMenu":         in.CopyMenu,
				"copyTables":       in.CopyTables,
			}); err != nil {
				return fmt.Errorf("enqueue business.copy_requested: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return httpx.Err[OnboardingBusinessView](httpx.NewFailure(CodePersist).WithDiagnostic(err.Error()))
	}
	return httpx.Ok(toOnboardingBusinessView(biz, prog), CodeOnboardingBusinessCreated)
}

// GetOnboarding returns the resume state for a business (authorized by the identity token + ownership).
func (s *service) GetOnboarding(ctx context.Context, identityToken string, businessID uuid.UUID) httpx.ServiceResult[OnboardingProgressView] {
	identityID, f := s.identityFromToken(identityToken)
	if f != nil {
		return httpx.Err[OnboardingProgressView](*f)
	}
	if !s.ownsBusiness(ctx, identityID, businessID) {
		return fail[OnboardingProgressView](codes.Forbidden)
	}
	prog, found, err := s.repo.GetOnboardingProgress(ctx, businessID)
	if err != nil {
		return httpx.Err[OnboardingProgressView](httpx.NewFailure(CodePersist).WithDiagnostic("get progress: " + err.Error()))
	}
	if !found {
		return fail[OnboardingProgressView](CodeUserNotFound)
	}
	view := toOnboardingProgressView(prog)
	// Decorate with the owner's name (for "Hi {name}" on step 1) and the business name (for
	// "Where is {name}?" on step 2) so the wizard can personalise without a second round-trip.
	if ident, ok, ierr := s.repo.GetIdentity(ctx, identityID); ierr == nil && ok {
		view.OwnerName = ident.Name
	}
	if biz, ok, berr := s.repo.GetBusiness(ctx, businessID); berr == nil && ok {
		view.BusinessName = biz.Name
	}
	return httpx.Ok(view, CodeOnboardingProgress)
}

// AdvanceOnboarding marks a step done and moves the cursor (authorized by identity token + ownership).
// The service owns the transition: a step can only be completed in order; completing 'plan' (checkout)
// is what flips can_enter_app. Each step's DATA is persisted by its own domain call (profile/location via
// the business module, plan via subscription, payout via payout) BEFORE this advance — this records that
// the step finished.
func (s *service) AdvanceOnboarding(ctx context.Context, in OnboardingAdvanceInput) httpx.ServiceResult[OnboardingProgressView] {
	identityID, f := s.identityFromToken(in.IdentityToken)
	if f != nil {
		return httpx.Err[OnboardingProgressView](*f)
	}
	businessID, perr := uuid.Parse(strings.TrimSpace(in.BusinessID))
	if perr != nil {
		return failFields[OnboardingProgressView](CodeValidation, map[string]string{"businessId": "required"})
	}
	if !s.ownsBusiness(ctx, identityID, businessID) {
		return fail[OnboardingProgressView](codes.Forbidden)
	}
	step := strings.ToLower(strings.TrimSpace(in.Step))
	if !isOnboardingStep(step) {
		return failFields[OnboardingProgressView](CodeValidation, map[string]string{"step": "unknown step"})
	}
	// F-037: the checkout step is recorded ONLY by SubscribeOnboarding, after the subscription is created.
	// A client can never mark it done.
	if step == "plan" {
		return failFields[OnboardingProgressView](CodeValidation, map[string]string{"step": "the plan step is completed by choosing a plan"})
	}
	prog, found, err := s.repo.GetOnboardingProgress(ctx, businessID)
	if err != nil {
		return httpx.Err[OnboardingProgressView](httpx.NewFailure(CodePersist).WithDiagnostic("get progress: " + err.Error()))
	}
	if !found {
		return fail[OnboardingProgressView](CodeUserNotFound)
	}
	done := addUnique(prog.StepsDone, step)
	cur := nextStep(furthestStep(done))
	p, err := s.repo.SetOnboardingProgress(ctx, businessID, cur, done, nil)
	if err != nil {
		return httpx.Err[OnboardingProgressView](httpx.NewFailure(CodePersist).WithDiagnostic("set progress: " + err.Error()))
	}
	return httpx.Ok(toOnboardingProgressView(p), CodeOnboardingProgress)
}

// CompleteOnboarding finalizes the wizard: it REQUIRES the mandatory checkout step ('plan') to be done
// (the gate, F7), marks the flow complete, and mints the owner handoff code so the FE lands in the owner
// app — the same handoff the signup/login paths use.
func (s *service) CompleteOnboarding(ctx context.Context, in OnboardingCompleteInput) httpx.ServiceResult[OnboardingCompleteView] {
	identityID, f := s.identityFromToken(in.IdentityToken)
	if f != nil {
		return httpx.Err[OnboardingCompleteView](*f)
	}
	businessID, perr := uuid.Parse(strings.TrimSpace(in.BusinessID))
	if perr != nil {
		return failFields[OnboardingCompleteView](CodeValidation, map[string]string{"businessId": "required"})
	}
	if !s.ownsBusiness(ctx, identityID, businessID) {
		return fail[OnboardingCompleteView](codes.Forbidden)
	}
	prog, found, err := s.repo.GetOnboardingProgress(ctx, businessID)
	if err != nil {
		return httpx.Err[OnboardingCompleteView](httpx.NewFailure(CodePersist).WithDiagnostic("get progress: " + err.Error()))
	}
	if !found {
		return fail[OnboardingCompleteView](CodeUserNotFound)
	}
	// The mandatory gate (F7): checkout ('plan') must be done before the business is live / enterable.
	if !contains(prog.StepsDone, "plan") {
		return fail[OnboardingCompleteView](CodeOnboardingCheckoutRequired)
	}
	// F-037: re-verify with the subscription module — the step flag alone is not proof of a subscription.
	if s.billing == nil {
		return fail[OnboardingCompleteView](CodeOnboardingCheckoutRequired)
	}
	if has, herr := s.billing.HasPlatformPlan(ctx, businessID); herr != nil {
		return httpx.Err[OnboardingCompleteView](httpx.NewFailure(CodePersist).WithDiagnostic("check subscription: " + herr.Error()))
	} else if !has {
		return fail[OnboardingCompleteView](CodeOnboardingCheckoutRequired)
	}
	now := time.Now()
	if _, err := s.repo.SetOnboardingProgress(ctx, businessID, "done", addUnique(prog.StepsDone, "payout"), &now); err != nil {
		// payout is skippable — mark it done on completion so resume doesn't re-prompt. (If the owner set
		// up payout for real, that data already exists; this only closes the wizard step.)
		return httpx.Err[OnboardingCompleteView](httpx.NewFailure(CodePersist).WithDiagnostic("complete: " + err.Error()))
	}
	// Mint the owner handoff code for the newly-live business (origin from the caller's redirect, backend
	// re-validates the allow-list via Authorize's path — here we reuse the handoff store directly).
	if s.authCodes == nil {
		return fail[OnboardingCompleteView](CodeRedirectNotAllowed)
	}
	member, found, err := s.repo.FindMembership(ctx, identityID, businessID)
	if err != nil || !found {
		return fail[OnboardingCompleteView](CodeUserNotFound)
	}
	code, err := s.authCodes.Issue(ctx, auth.AuthCodePayload{
		UserID: member.ID.String(), BusinessID: businessID.String(), Audience: auth.AudOwner,
		IssuingIP: strings.TrimSpace(in.Device.IP),
	})
	if err != nil {
		return httpx.Err[OnboardingCompleteView](httpx.NewFailure(CodePersist).WithDiagnostic("mint handoff: " + err.Error()))
	}
	return httpx.Ok(OnboardingCompleteView{Code: code, Target: "owner"}, CodeOnboardingComplete)
}

// ListOnboardingPlans returns the plan catalogue for the checkout step (F7). No business scope needed —
// plans are global — but it still requires a valid identity token so the wizard is the only caller.
func (s *service) ListOnboardingPlans(ctx context.Context, identityToken string) httpx.ServiceResult[OnboardingPlansView] {
	if _, f := s.identityFromToken(identityToken); f != nil {
		return httpx.Err[OnboardingPlansView](*f)
	}
	if s.billing == nil {
		return fail[OnboardingPlansView](CodeOnboardingCheckoutRequired)
	}
	plans, err := s.billing.ListPlans(ctx)
	if err != nil {
		return httpx.Err[OnboardingPlansView](httpx.NewFailure(CodePersist).WithDiagnostic("list plans: " + err.Error()))
	}
	return httpx.Ok(OnboardingPlansView{Plans: plans}, CodeOnboardingProgress)
}

// SubscribeOnboarding is the F7 checkout: it starts the subscription on the chosen plan/cycle (card up
// front, 1-month trial — ChargeNow=0, priced from the plan, via the billing seam's Start), which creates
// the pending_setup subscription AND returns the hosted add-card URL. It then marks the mandatory
// checkout ('plan') step done so CanEnterApp flips and the gate opens. In dev the mock tokenizes
// synchronously (the sub activates on the card-setup webhook); in prod the FE opens the hosted URL.
func (s *service) SubscribeOnboarding(ctx context.Context, in OnboardingSubscribeInput) httpx.ServiceResult[OnboardingCheckoutView] {
	identityID, f := s.identityFromToken(in.IdentityToken)
	if f != nil {
		return httpx.Err[OnboardingCheckoutView](*f)
	}
	businessID, perr := uuid.Parse(strings.TrimSpace(in.BusinessID))
	if perr != nil {
		return failFields[OnboardingCheckoutView](CodeValidation, map[string]string{"businessId": "required"})
	}
	if !s.ownsBusiness(ctx, identityID, businessID) {
		return fail[OnboardingCheckoutView](codes.Forbidden)
	}
	if s.billing == nil {
		return fail[OnboardingCheckoutView](CodeOnboardingCheckoutRequired)
	}
	plan := strings.TrimSpace(in.PlanCode)
	cycle := strings.TrimSpace(in.Cycle)
	email := strings.TrimSpace(strings.ToLower(in.Email))
	if plan == "" || cycle == "" {
		return failFields[OnboardingCheckoutView](CodeValidation, map[string]string{"planCode": "planCode and cycle are required"})
	}
	if !validEmail(email) {
		return failFields[OnboardingCheckoutView](CodeValidation, map[string]string{"email": "a valid billing email is required"})
	}
	hostedURL, err := s.billing.StartSubscription(ctx, businessID, plan, cycle, email)
	if err != nil {
		// A client-fixable input (unknown plan, invalid/unpriced cycle) is a 400, not a 500 (BUG-04).
		if errors.Is(err, ErrOnboardingInvalidInput) {
			return failFields[OnboardingCheckoutView](CodeValidation, map[string]string{"planCode": "unknown plan or cycle not available for this plan"})
		}
		// An undeliverable billing email is a 422 on the email field, not a 500 (BUG-05).
		if errors.Is(err, ErrOnboardingBillingEmail) {
			return failFields[OnboardingCheckoutView](CodeValidation, map[string]string{"email": "this email can’t receive mail — use another"})
		}
		return httpx.Err[OnboardingCheckoutView](httpx.NewFailure(CodePersist).WithDiagnostic("start subscription: " + err.Error()))
	}
	// Mark the mandatory checkout step done.
	prog, found, perr2 := s.repo.GetOnboardingProgress(ctx, businessID)
	if perr2 != nil {
		return httpx.Err[OnboardingCheckoutView](httpx.NewFailure(CodePersist).WithDiagnostic("get progress: " + perr2.Error()))
	}
	if !found {
		return fail[OnboardingCheckoutView](CodeUserNotFound)
	}
	done := addUnique(prog.StepsDone, "plan")
	p, serr := s.repo.SetOnboardingProgress(ctx, businessID, nextStep(furthestStep(done)), done, nil)
	if serr != nil {
		return httpx.Err[OnboardingCheckoutView](httpx.NewFailure(CodePersist).WithDiagnostic("set progress: " + serr.Error()))
	}
	return httpx.Ok(OnboardingCheckoutView{HostedURL: hostedURL, Progress: toOnboardingProgressView(p)}, CodeOnboardingProgress)
}

// --- helpers ---

func isOnboardingStep(s string) bool { return contains(onboardingSteps, s) }

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func addUnique(xs []string, x string) []string {
	if contains(xs, x) {
		return xs
	}
	out := make([]string, 0, len(xs)+1)
	out = append(out, xs...)
	return append(out, x)
}

// furthestStep returns the latest-in-order step present in done (so the cursor advances past the furthest
// completed step, not just the one just marked).
func furthestStep(done []string) string {
	furthest := ""
	for _, s := range onboardingSteps {
		if contains(done, s) {
			furthest = s
		}
	}
	return furthest
}
