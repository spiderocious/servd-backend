package business

import (
	"context"
	"encoding/json"
	"net/mail"
	"net/url"
	"servd/backend/internal/cosmos/catalogue"
	"strings"
	"time"
	"unicode/utf8"

	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// service is the business module's logic (RFC §3c). Typed in, ServiceResult out; never sees gin.
// Every query is tenant-scoped by the businessID taken from the caller's token — a resource that
// belongs to another tenant simply isn't found here (no enumeration), which is the safe default.
type service struct {
	repo  Repository
	audit audit.Reader // owner audit-log read model (#14); nil ⇒ audit endpoint unavailable
}

// NewService assembles the business service. auditReader is the owner audit read model (#14); it may
// be nil (then the audit endpoint returns a server-fault rather than panicking).
func NewService(repo Repository, auditReader audit.Reader) *service {
	return &service{repo: repo, audit: auditReader}
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func failFields[T any](c codes.Code, f map[string]string) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(c).WithFields(f))
}
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// errAuditUnavailable is used only if the audit reader wasn't wired (a composition error, not a
// user error) — surfaced as a server fault via persist() so it's loud, not silent.
var errAuditUnavailable = errorString("audit reader not configured")

type errorString string

func (e errorString) Error() string { return string(e) }

// --- profile ---

func (s *service) GetBusiness(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[BusinessView] {
	row, found, err := s.repo.GetBusiness(ctx, businessID)
	if err != nil {
		return persist[BusinessView]("get business", err)
	}
	if !found {
		return fail[BusinessView](CodeNotFound)
	}
	return httpx.Ok(toBusinessView(row), CodeProfile)
}

func (s *service) UpdateProfile(ctx context.Context, businessID uuid.UUID, in ProfileInput, allowed func(catalogue.Perm) (httpx.Failure, bool)) httpx.ServiceResult[BusinessView] {
	name := strings.TrimSpace(in.Name)
	tz := strings.TrimSpace(in.Timezone)
	f := map[string]string{}
	if name == "" {
		f["name"] = "required"
	}
	if tz == "" {
		f["timezone"] = "required"
	}
	for k, v := range validateProfileFields(name, tz, in) {
		f[k] = v
	}
	if len(f) > 0 {
		return failFields[BusinessView](CodeValidation, f)
	}
	// Sprint 022: each group of profile fields has its own permission, checked only for what CHANGED:
	// logo (org.logo.change), legal details (org.legal.edit), everything else (org.profile.edit).
	if allowed != nil {
		cur, found, gerr := s.repo.GetBusiness(ctx, businessID)
		if gerr != nil {
			return persist[BusinessView]("get business", gerr)
		}
		if found {
			chg := func(a *string, b *string) bool { return strings.TrimSpace(deref(a)) != strings.TrimSpace(deref(b)) }
			var need []catalogue.Perm
			if chg(in.LogoURL, cur.LogoUrl) {
				need = append(need, catalogue.PermOrgLogoChange)
			}
			if chg(in.LegalName, cur.LegalName) || chg(in.CACNumber, cur.CacNumber) || chg(in.TaxID, cur.TaxID) {
				need = append(need, catalogue.PermOrgLegalEdit)
			}
			if name != cur.Name || tz != cur.Timezone || chg(in.Type, cur.Type) || chg(in.Cuisine, cur.Cuisine) || chg(in.Email, cur.Email) || chg(in.Phone, cur.Phone) {
				need = append(need, catalogue.PermOrgProfileEdit)
			}
			for _, p := range need {
				if f, ok := allowed(p); !ok {
					return httpx.Err[BusinessView](f)
				}
			}
		}
	}
	// Normalise the optional #6 fields: blank → nil (clear). The repo sets them to the value sent.
	in.LegalName, in.Email, in.Phone = trimPtr(in.LegalName), trimPtr(in.Email), trimPtr(in.Phone)
	in.CACNumber, in.TaxID, in.LogoURL = trimPtr(in.CACNumber), trimPtr(in.TaxID), trimPtr(in.LogoURL)
	row, err := s.repo.UpdateProfile(ctx, businessID, name, trimPtr(in.Type), trimPtr(in.Cuisine), tz, in)
	if err != nil {
		return persist[BusinessView]("update profile", err)
	}
	return httpx.Ok(toBusinessView(row), CodeProfileSaved)
}

// DeleteAccount soft-deletes the business (owner gap c — Settings → danger zone). It is destructive
// and guarded by a type-the-name-to-confirm step: the caller must echo the business's exact name
// (trimmed, case-insensitive) or it is rejected, so a stray click can't wipe the account. On success
// the business is marked 'deleted' (NO row purge — retention/purge is a separate policy) and the
// tenant's live sessions are revoked so the deletion bites immediately (the money-path status gate
// already blocks any non-active business). Idempotent: deleting an already-deleted business is
// already-deleted, not an error-after-the-fact.
func (s *service) DeleteAccount(ctx context.Context, businessID uuid.UUID, in DeleteAccountInput) httpx.ServiceResult[struct{}] {
	row, found, err := s.repo.GetBusiness(ctx, businessID)
	if err != nil {
		return persist[struct{}]("get business", err)
	}
	if !found {
		return fail[struct{}](CodeNotFound)
	}
	if row.Status == "deleted" {
		return fail[struct{}](CodeAlreadyDeleted)
	}
	// Confirm-by-name: the typed name must match the stored name exactly (trim + case-insensitive).
	if !strings.EqualFold(strings.TrimSpace(in.ConfirmName), strings.TrimSpace(row.Name)) {
		return failFields[struct{}](CodeConfirmNameMismatch, map[string]string{"confirmName": "must match the restaurant name exactly"})
	}
	rows, err := s.repo.SoftDelete(ctx, businessID, trimPtr(&in.Reason))
	if err != nil {
		return persist[struct{}]("soft delete", err)
	}
	if rows == 0 {
		// Raced with another delete between our read and write.
		return fail[struct{}](CodeAlreadyDeleted)
	}
	// Revoke the tenant's live sessions so the owner can't keep operating through the refresh window.
	// A revoke failure must not leave the business un-deleted (the status flip already committed), so
	// surface it as a server fault for retry/alerting rather than rolling back the delete.
	if err := s.repo.RevokeBusinessSessions(ctx, businessID); err != nil {
		return persist[struct{}]("revoke sessions", err)
	}
	return httpx.Ok(struct{}{}, CodeAccountDeleted)
}

// --- audit log (#14) ---

// ListAudit returns the owner's audit events (who/what/where/when), newest first — the Settings →
// Audit log screen. CRITICAL: the business id is taken from the caller's token and forced onto the
// query, never from a request param, so an owner can only ever read THEIR OWN business's events
// (the admin console's /admin/audit is the cross-business view; this is not). Optional filters:
// action (exact match) and since (lower time bound); limit is clamped by the audit lib (≤500).
func (s *service) ListAudit(ctx context.Context, businessID uuid.UUID, q AuditQuery) httpx.ServiceResult[[]AuditView] {
	if s.audit == nil {
		return persist[[]AuditView]("audit", errAuditUnavailable)
	}
	events, err := s.audit.List(ctx, audit.Query{
		BusinessID: businessID.String(), // forced — tenant isolation
		Action:     strings.TrimSpace(q.Action),
		Since:      q.Since,
		Limit:      q.Limit,
	})
	if err != nil {
		return persist[[]AuditView]("list audit", err)
	}
	out := make([]AuditView, 0, len(events))
	for _, e := range events {
		out = append(out, toAuditView(e))
	}
	return httpx.Ok(out, CodeAuditList)
}

// --- onboarding / setup-progress (#28) ---

// setupSteps is the fixed order the dashboard card renders. Kept here (backend owns which steps
// count) so the FE stops hardcoding the list.
var setupStepOrder = []string{"logo", "menu", "tables", "staff"}

// GetOnboarding composes the setup card: each step's done-ness derived LIVE from real signals
// (logo_url set; menu/tables/staff rows exist), plus the persisted dismissed flag. Nothing is a
// stored guess, so the card can't drift from reality.
func (s *service) GetOnboarding(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[OnboardingView] {
	biz, found, err := s.repo.GetBusiness(ctx, businessID)
	if err != nil {
		return persist[OnboardingView]("get business", err)
	}
	if !found {
		return fail[OnboardingView](CodeNotFound)
	}
	menuN, tablesN, staffN, err := s.repo.SetupCounts(ctx, businessID)
	if err != nil {
		return persist[OnboardingView]("setup counts", err)
	}
	dismissed := false
	if ob, ok, err := s.repo.GetOnboarding(ctx, businessID); err != nil {
		return persist[OnboardingView]("get onboarding", err)
	} else if ok {
		dismissed = ob.Dismissed
	}

	done := map[string]bool{
		"logo":   biz.LogoUrl != nil && strings.TrimSpace(*biz.LogoUrl) != "",
		"menu":   menuN > 0,
		"tables": tablesN > 0,
		"staff":  staffN > 0,
	}
	return httpx.Ok(buildOnboardingView(done, dismissed), CodeOnboarding)
}

// DismissOnboarding persists the owner's dismissal of the setup card, then returns the current view
// (now dismissed:true) so the client has the fresh state in one round trip.
func (s *service) DismissOnboarding(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[OnboardingView] {
	if _, err := s.repo.DismissOnboarding(ctx, businessID); err != nil {
		return persist[OnboardingView]("dismiss onboarding", err)
	}
	return s.GetOnboarding(ctx, businessID)
}

func buildOnboardingView(done map[string]bool, dismissed bool) OnboardingView {
	v := OnboardingView{
		Steps: make([]OnboardingStep, 0, len(setupStepOrder)),
		Total: len(setupStepOrder), Dismissed: dismissed,
	}
	for _, id := range setupStepOrder {
		d := done[id]
		v.Steps = append(v.Steps, OnboardingStep{ID: id, Done: d})
		if d {
			v.CompletedCount++
		}
	}
	return v
}

// --- branches ---

func (s *service) ListBranches(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]BranchView] {
	rows, err := s.repo.ListBranches(ctx, businessID)
	if err != nil {
		return persist[[]BranchView]("list branches", err)
	}
	out := make([]BranchView, 0, len(rows))
	for _, b := range rows {
		out = append(out, toBranchView(b))
	}
	return httpx.Ok(out, CodeBranches)
}

func (s *service) CreateBranch(ctx context.Context, businessID uuid.UUID, in BranchInput) httpx.ServiceResult[BranchView] {
	if strings.TrimSpace(in.Name) == "" {
		return failFields[BranchView](CodeValidation, map[string]string{"name": "required"})
	}
	in.Name = strings.TrimSpace(in.Name)
	row, err := s.repo.CreateBranch(ctx, businessID, in, false) // only signup creates the default branch
	if err != nil {
		return persist[BranchView]("create branch", err)
	}
	return httpx.Ok(toBranchView(row), CodeBranchSaved)
}

func (s *service) UpdateBranch(ctx context.Context, businessID, branchID uuid.UUID, in BranchInput) httpx.ServiceResult[BranchView] {
	if strings.TrimSpace(in.Name) == "" {
		return failFields[BranchView](CodeValidation, map[string]string{"name": "required"})
	}
	if _, found, err := s.repo.GetBranch(ctx, businessID, branchID); err != nil {
		return persist[BranchView]("get branch", err)
	} else if !found {
		return fail[BranchView](CodeBranchNotFound)
	}
	in.Name = strings.TrimSpace(in.Name)
	row, err := s.repo.UpdateBranch(ctx, businessID, branchID, in)
	if err != nil {
		return persist[BranchView]("update branch", err)
	}
	return httpx.Ok(toBranchView(row), CodeBranchUpdated)
}

// --- areas ---

func (s *service) ListAreas(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]AreaView] {
	if _, found, err := s.repo.GetBranch(ctx, businessID, branchID); err != nil {
		return persist[[]AreaView]("get branch", err)
	} else if !found {
		return fail[[]AreaView](CodeBranchNotFound)
	}
	rows, err := s.repo.ListAreas(ctx, branchID)
	if err != nil {
		return persist[[]AreaView]("list areas", err)
	}
	out := make([]AreaView, 0, len(rows))
	for _, a := range rows {
		out = append(out, toAreaView(a))
	}
	return httpx.Ok(out, CodeAreas)
}

func (s *service) CreateArea(ctx context.Context, businessID uuid.UUID, in AreaInput) httpx.ServiceResult[AreaView] {
	branchID, ok := parseID(in.BranchID)
	if !ok || strings.TrimSpace(in.Name) == "" {
		return failFields[AreaView](CodeValidation, map[string]string{"name": "name and a valid branchId are required"})
	}
	// tenant guard: the branch must belong to this business.
	if _, found, err := s.repo.GetBranch(ctx, businessID, branchID); err != nil {
		return persist[AreaView]("get branch", err)
	} else if !found {
		return fail[AreaView](CodeBranchNotFound)
	}
	row, err := s.repo.CreateArea(ctx, businessID, branchID, strings.TrimSpace(in.Name), in.SortOrder)
	if err != nil {
		return persist[AreaView]("create area", err)
	}
	return httpx.Ok(toAreaView(row), CodeAreaSaved)
}

// --- devices ---

func (s *service) ListDevices(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]DeviceView] {
	if _, found, err := s.repo.GetBranch(ctx, businessID, branchID); err != nil {
		return persist[[]DeviceView]("get branch", err)
	} else if !found {
		return fail[[]DeviceView](CodeBranchNotFound)
	}
	rows, err := s.repo.ListDevices(ctx, branchID)
	if err != nil {
		return persist[[]DeviceView]("list devices", err)
	}
	out := make([]DeviceView, 0, len(rows))
	for _, d := range rows {
		out = append(out, toDeviceView(d))
	}
	return httpx.Ok(out, CodeDevices)
}

// validDeviceKinds mirrors the devices.kind CHECK constraint in the schema (migration 000002).
// Validating here turns a bad kind into a clean 422 instead of a DB CHECK violation surfacing as
// a 500. The schema stays the single source of truth; this list must track it.
var validDeviceKinds = map[string]bool{"kitchen": true, "register": true}

func (s *service) CreateDevice(ctx context.Context, businessID uuid.UUID, in DeviceInput) httpx.ServiceResult[DeviceView] {
	branchID, ok := parseID(in.BranchID)
	kind := strings.TrimSpace(in.Kind)
	if !ok || kind == "" || strings.TrimSpace(in.Label) == "" {
		return failFields[DeviceView](CodeValidation, map[string]string{"device": "branchId, kind and label are required"})
	}
	if !validDeviceKinds[kind] {
		return failFields[DeviceView](CodeValidation, map[string]string{"kind": "must be one of: kitchen, register"})
	}
	if _, found, err := s.repo.GetBranch(ctx, businessID, branchID); err != nil {
		return persist[DeviceView]("get branch", err)
	} else if !found {
		return fail[DeviceView](CodeBranchNotFound)
	}
	row, err := s.repo.CreateDevice(ctx, businessID, branchID, kind, strings.TrimSpace(in.Label))
	if err != nil {
		return persist[DeviceView]("create device", err)
	}
	return httpx.Ok(toDeviceView(row), CodeDeviceSaved)
}

func (s *service) SetDeviceLocked(ctx context.Context, businessID, deviceID uuid.UUID, locked bool) httpx.ServiceResult[DeviceView] {
	dev, found, err := s.repo.GetDevice(ctx, businessID, deviceID)
	if err != nil {
		return persist[DeviceView]("get device", err)
	}
	if !found {
		return fail[DeviceView](CodeDeviceNotFound)
	}
	if err := s.repo.SetDeviceLocked(ctx, deviceID, locked); err != nil {
		return persist[DeviceView]("set device locked", err)
	}
	dev.Locked = locked
	return httpx.Ok(toDeviceView(dev), CodeDeviceLocked)
}

// --- settings (#30 typed preferences schema) ---

// GetSettings returns the business's preferences as the typed schema (#30). A business with nothing
// saved yet gets the full default set (never an empty {} the FE must guess at), so the Preferences
// tab always renders a complete, correct form. The wire shape is unchanged from the FE's view (a flat
// object under `settings`), but it is now validated + defaulted, not an opaque passthrough.
func (s *service) GetSettings(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[SettingsView] {
	prefs, _, err := s.loadPreferences(ctx, businessID)
	if err != nil {
		return persist[SettingsView]("get settings", err)
	}
	return httpx.Ok(SettingsView{BusinessID: businessID.String(), Settings: json.RawMessage(prefs.toJSON())}, CodeSettings)
}

// UpdateSettings validates the payload into the typed schema (unknown keys dropped, missing keys
// defaulted, values clamped) and persists it. Rejects a non-object / invalid-JSON body.
func (s *service) UpdateSettings(ctx context.Context, businessID uuid.UUID, raw json.RawMessage, allowed func(catalogue.Perm) (httpx.Failure, bool)) httpx.ServiceResult[SettingsView] {
	prefs, ok := parsePreferences(raw)
	if !ok {
		return failFields[SettingsView](CodeValidation, map[string]string{"settings": "must be a valid preferences object"})
	}
	// Sprint 022: saving a group of settings needs that group's own permission (only groups that changed).
	if allowed != nil {
		cur, _, lerr := s.loadPreferences(ctx, businessID)
		if lerr != nil {
			return persist[SettingsView]("load settings", lerr)
		}
		for _, p := range changedGroups(cur, prefs) {
			if f, ok := allowed(p); !ok {
				return httpx.Err[SettingsView](f)
			}
		}
	}
	row, err := s.repo.UpsertSettings(ctx, businessID, prefs.toJSON())
	if err != nil {
		return persist[SettingsView]("upsert settings", err)
	}
	return httpx.Ok(toSettingsView(row), CodeSettingsSaved)
}

// loadPreferences reads the stored preferences, falling back to defaults when none are saved or the
// stored value is unparseable (self-healing — a legacy blob never breaks a behavioural read). The
// bool reports whether a row existed.
func (s *service) loadPreferences(ctx context.Context, businessID uuid.UUID) (Preferences, bool, error) {
	row, found, err := s.repo.GetSettings(ctx, businessID)
	if err != nil {
		return Preferences{}, false, err
	}
	if !found {
		return defaultPreferences(), false, nil
	}
	prefs, ok := parsePreferences(json.RawMessage(row.Settings))
	if !ok {
		return defaultPreferences(), true, nil
	}
	return prefs, true, nil
}

// --- cross-module seam ---

func (s *service) BranchExists(ctx context.Context, businessID, branchID uuid.UUID) (bool, error) {
	_, found, err := s.repo.GetBranch(ctx, businessID, branchID)
	return found, err
}

// Preferences exposes the typed, behavioural business preferences to other modules (#30 wiring): the
// order module reads AutoAccept, the guest flows read Tips/DefaultTip/ShowPrep/ShowSoldOut, and
// reports read the target prep time (#16). Always returns a complete set (defaults when unsaved), so
// a caller never has to special-case "no settings yet".
func (s *service) Preferences(ctx context.Context, businessID uuid.UUID) (BehaviourPrefs, error) {
	prefs, _, err := s.loadPreferences(ctx, businessID)
	if err != nil {
		return BehaviourPrefs{}, err
	}
	return BehaviourPrefs{
		AutoAccept:        prefs.AutoAccept,
		PrintTicket:       prefs.PrintTicket,
		TargetPrepMinutes: prefs.targetPrepMinutes(),
		LateAfterMinutes:  prefs.lateAfterMinutes(),
		FlagLate:          prefs.FlagLate,
		ShowPrepTimes:     prefs.ShowPrep,
		ShowSoldOut:       prefs.ShowSoldOut,
		TipsEnabled:       prefs.Tips,
		DefaultTipPercent: prefs.DefaultTip,

		ShowPricesWithTaxIncluded: prefs.ShowPricesWithTaxIncluded,
		RoundTaxToNearestNaira:    prefs.RoundTaxToNearestNaira,
		PrintTaxNumbersOnReceipts: prefs.PrintTaxNumbersOnReceipts,
	}, nil
}

// trimPtr trims an optional string, returning nil for an empty/blank one.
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

var _ Service = (*service)(nil)

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// validateProfileFields bounds every profile field (QA ST-35..40): a restaurant name fits a receipt, the
// email/phone look like an email/phone, the timezone is a real IANA zone and the logo is an http(s) URL —
// never javascript:/data: (it is rendered as an <img>/link in other apps).
func validateProfileFields(name, tz string, in ProfileInput) map[string]string {
	f := map[string]string{}
	if utf8.RuneCountInString(name) > 100 {
		f["name"] = "must be at most 100 characters"
	}
	if tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			f["timezone"] = "must be a valid time zone, e.g. Africa/Lagos"
		}
	}
	if e := strings.TrimSpace(deref(in.Email)); e != "" {
		if len(e) > 254 {
			f["email"] = "is too long"
		} else if a, err := mail.ParseAddress(e); err != nil || a.Address != e {
			f["email"] = "must be a valid email address"
		}
	}
	if ph := strings.TrimSpace(deref(in.Phone)); ph != "" {
		digits := 0
		ok := true
		for i, r := range ph {
			switch {
			case r >= '0' && r <= '9':
				digits++
			case r == '+' && i == 0, r == ' ', r == '-', r == '(', r == ')', r == '.':
			default:
				ok = false
			}
		}
		if !ok || digits < 7 || digits > 15 {
			f["phone"] = "must be a valid phone number"
		}
	}
	if u := strings.TrimSpace(deref(in.LogoURL)); u != "" {
		if pu, err := url.Parse(u); err != nil || (pu.Scheme != "https" && pu.Scheme != "http") || pu.Host == "" || len(u) > 1000 {
			f["logoUrl"] = "must be an http(s) link"
		}
	}
	for k, p := range map[string]*string{"legalName": in.LegalName, "cacNumber": in.CACNumber, "taxId": in.TaxID, "cuisine": in.Cuisine, "type": in.Type} {
		if utf8.RuneCountInString(strings.TrimSpace(deref(p))) > 100 {
			f[k] = "must be at most 100 characters"
		}
	}
	return f
}
