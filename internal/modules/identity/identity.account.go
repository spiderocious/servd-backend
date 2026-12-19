package identity

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base32"
	"strings"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

// Account security (#1 password, #2 2FA/TOTP, #4 sessions). All methods are owner/staff self-service:
// they act on the authenticated user themselves (userID from the token), never on another user — so
// there is no cross-user authz surface here.

const (
	minPasswordLen = 10 // #1: minimum new-password length
	totpIssuer     = "Servd"
	backupCodeN    = 10 // #2: number of one-time backup codes issued
)

// ChangePassword sets or changes the authenticated user's password (#1). If the account already has
// a password, the correct `current` must be supplied (verified constant-time); OTP-only accounts
// (no password yet) set their first one with no `current`. Never reveals whether a password existed.
func (s *service) ChangePassword(ctx context.Context, userID uuid.UUID, in ChangePasswordInput) httpx.ServiceResult[struct{}] {
	if len([]rune(in.Next)) < minPasswordLen {
		return fail[struct{}](CodeWeakPassword)
	}
	cred, hasCred, err := s.repo.GetCredentials(ctx, userID)
	if err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("get credentials: " + err.Error()))
	}
	// If a password is already set, the current one must match.
	if hasCred && cred.PasswordHash != nil && *cred.PasswordHash != "" {
		if !auth.VerifySecret(in.Current, *cred.PasswordHash) {
			return fail[struct{}](CodeWrongPassword)
		}
	}
	hash, err := auth.HashSecret(in.Next)
	if err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("hash password: " + err.Error()))
	}
	if err := s.repo.SetPassword(ctx, userID, hash); err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("set password: " + err.Error()))
	}
	return httpx.Ok(struct{}{}, CodePasswordChanged)
}

// --- #2 two-step verification (TOTP) ---

// TwoFactorStatus reports whether 2FA is active (a secret AND backup codes present) + how many codes
// remain. A staged-but-unverified secret (no backup codes) reads as not-enabled.
func (s *service) TwoFactorStatus(ctx context.Context, userID uuid.UUID) httpx.ServiceResult[TwoFactorStatusView] {
	cred, has, err := s.repo.GetCredentials(ctx, userID)
	if err != nil {
		return httpx.Err[TwoFactorStatusView](httpx.NewFailure(CodePersist).WithDiagnostic("get credentials: " + err.Error()))
	}
	v := TwoFactorStatusView{}
	if has && cred.TotpSecret != nil && *cred.TotpSecret != "" && len(cred.BackupCodes) > 0 {
		v.Enabled = true
		v.BackupCodesLeft = len(cred.BackupCodes)
	}
	return httpx.Ok(v, CodeTwoFactorStatus)
}

// EnrolTotp stages a new TOTP secret and returns the provisioning URI (QR) + secret for manual entry.
// 2FA is NOT active until VerifyTotp succeeds. Re-enrolling overwrites any prior staged secret and
// clears backup codes (so a half-finished enrolment can always be restarted cleanly).
func (s *service) EnrolTotp(ctx context.Context, userID uuid.UUID, accountLabel string) httpx.ServiceResult[TotpEnrolView] {
	key, err := totp.Generate(totp.GenerateOpts{Issuer: totpIssuer, AccountName: accountLabel})
	if err != nil {
		return httpx.Err[TotpEnrolView](httpx.NewFailure(CodePersist).WithDiagnostic("totp generate: " + err.Error()))
	}
	if err := s.repo.StageTotpSecret(ctx, userID, key.Secret()); err != nil {
		return httpx.Err[TotpEnrolView](httpx.NewFailure(CodePersist).WithDiagnostic("stage totp: " + err.Error()))
	}
	return httpx.Ok(TotpEnrolView{Secret: key.Secret(), ProvisioningURI: key.URL()}, CodeTotpEnrolled)
}

// VerifyTotp activates 2FA: it checks the code against the STAGED secret, and only on success writes
// the backup codes (which is what marks 2FA "enabled"). Returns the one-time backup codes (shown
// once; only hashes are stored). Fails if there is no staged secret, or the code is wrong.
func (s *service) VerifyTotp(ctx context.Context, userID uuid.UUID, code string) httpx.ServiceResult[TotpEnabledView] {
	cred, has, err := s.repo.GetCredentials(ctx, userID)
	if err != nil {
		return httpx.Err[TotpEnabledView](httpx.NewFailure(CodePersist).WithDiagnostic("get credentials: " + err.Error()))
	}
	if !has || cred.TotpSecret == nil || *cred.TotpSecret == "" {
		return fail[TotpEnabledView](CodeTotpNotEnrolling)
	}
	// Already enabled (secret + codes present)? Re-verifying isn't an enrolment step.
	if len(cred.BackupCodes) > 0 {
		return fail[TotpEnabledView](CodeTotpNotEnrolling)
	}
	if !totp.Validate(strings.TrimSpace(code), *cred.TotpSecret) {
		return fail[TotpEnabledView](CodeTotpWrong)
	}
	plain, hashes, err := generateBackupCodes()
	if err != nil {
		return httpx.Err[TotpEnabledView](httpx.NewFailure(CodePersist).WithDiagnostic("backup codes: " + err.Error()))
	}
	if err := s.repo.EnableTotp(ctx, userID, hashes); err != nil {
		return httpx.Err[TotpEnabledView](httpx.NewFailure(CodePersist).WithDiagnostic("enable totp: " + err.Error()))
	}
	return httpx.Ok(TotpEnabledView{BackupCodes: plain}, CodeTotpEnabled)
}

// DisableTotp turns 2FA off (clears secret + backup codes). To disable, the user proves possession
// with a current TOTP code OR an unused backup code — the same proof required to sign in, so a
// stolen session alone can't silently remove 2FA. Fails if 2FA isn't enabled or the proof is wrong.
func (s *service) DisableTotp(ctx context.Context, userID uuid.UUID, code string) httpx.ServiceResult[struct{}] {
	cred, has, err := s.repo.GetCredentials(ctx, userID)
	if err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("get credentials: " + err.Error()))
	}
	if !has || cred.TotpSecret == nil || *cred.TotpSecret == "" || len(cred.BackupCodes) == 0 {
		return fail[struct{}](CodeTotpNotEnabled)
	}
	if !s.proveTotp(cred, strings.TrimSpace(code)) {
		return fail[struct{}](CodeTotpWrong)
	}
	if err := s.repo.DisableTotp(ctx, userID); err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("disable totp: " + err.Error()))
	}
	return httpx.Ok(struct{}{}, CodeTotpDisabled)
}

// RegenerateBackupCodes issues a fresh set (invalidating the old), for a user who already has 2FA on
// and proves a current TOTP code. Returns the new codes once.
func (s *service) RegenerateBackupCodes(ctx context.Context, userID uuid.UUID, code string) httpx.ServiceResult[TotpEnabledView] {
	cred, has, err := s.repo.GetCredentials(ctx, userID)
	if err != nil {
		return httpx.Err[TotpEnabledView](httpx.NewFailure(CodePersist).WithDiagnostic("get credentials: " + err.Error()))
	}
	if !has || cred.TotpSecret == nil || *cred.TotpSecret == "" || len(cred.BackupCodes) == 0 {
		return fail[TotpEnabledView](CodeTotpNotEnabled)
	}
	if !totp.Validate(strings.TrimSpace(code), *cred.TotpSecret) {
		return fail[TotpEnabledView](CodeTotpWrong)
	}
	plain, hashes, err := generateBackupCodes()
	if err != nil {
		return httpx.Err[TotpEnabledView](httpx.NewFailure(CodePersist).WithDiagnostic("backup codes: " + err.Error()))
	}
	if err := s.repo.SetBackupCodes(ctx, userID, hashes); err != nil {
		return httpx.Err[TotpEnabledView](httpx.NewFailure(CodePersist).WithDiagnostic("set backup codes: " + err.Error()))
	}
	return httpx.Ok(TotpEnabledView{BackupCodes: plain}, CodeBackupRegenerated)
}

// proveTotp accepts either a valid live TOTP code or any one of the stored (hashed) backup codes.
func (s *service) proveTotp(cred CredentialRow, code string) bool {
	if cred.TotpSecret != nil && totp.Validate(code, *cred.TotpSecret) {
		return true
	}
	for _, h := range cred.BackupCodes {
		if auth.VerifySecret(code, h) {
			return true
		}
	}
	return false
}

// --- #4 signed-in devices / sessions ---

// ListSessions returns the user's live refresh sessions, marking the one that made this request
// (matched by the session id carried in the access token's sid claim) as current.
func (s *service) ListSessions(ctx context.Context, userID uuid.UUID, currentSID string) httpx.ServiceResult[[]SessionView] {
	rows, err := s.repo.ListSessions(ctx, userID)
	if err != nil {
		return httpx.Err[[]SessionView](httpx.NewFailure(CodePersist).WithDiagnostic("list sessions: " + err.Error()))
	}
	out := make([]SessionView, 0, len(rows))
	for _, r := range rows {
		out = append(out, SessionView{
			ID: r.ID.String(), DeviceLabel: r.DeviceLabel, Location: r.Location, UserName: r.UserName,
			Current:   subtle.ConstantTimeCompare([]byte(r.ID.String()), []byte(currentSID)) == 1,
			CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt, ExpiresAt: r.ExpiresAt,
		})
	}
	return httpx.Ok(out, CodeSessions)
}

// RevokeSession signs out one device. The session must belong to the caller (the repo update is
// scoped by user id, so revoking someone else's is a no-op → session-not-found).
func (s *service) RevokeSession(ctx context.Context, userID, sessionID uuid.UUID) httpx.ServiceResult[struct{}] {
	// Verify ownership first so a cross-user id returns 404 rather than a silent success.
	rows, err := s.repo.ListSessions(ctx, userID)
	if err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("list sessions: " + err.Error()))
	}
	owned := false
	for _, r := range rows {
		if r.ID == sessionID {
			owned = true
			break
		}
	}
	if !owned {
		return fail[struct{}](CodeSessionNotFound)
	}
	if err := s.repo.RevokeSession(ctx, sessionID, userID); err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("revoke session: " + err.Error()))
	}
	return httpx.Ok(struct{}{}, CodeSessionRevoked)
}

// RevokeOtherSessions signs out every device EXCEPT the current one (kept via the sid). "Sign out of
// all other devices."
func (s *service) RevokeOtherSessions(ctx context.Context, userID uuid.UUID, currentSID string) httpx.ServiceResult[struct{}] {
	keep, err := uuid.Parse(currentSID)
	if err != nil {
		// No/invalid current sid — revoke ALL would sign the caller out too, so refuse rather than
		// surprise them. (A valid access token always carries a sid.)
		return fail[struct{}](CodeSessionNotFound)
	}
	if err := s.repo.RevokeOtherSessions(ctx, userID, keep); err != nil {
		return httpx.Err[struct{}](httpx.NewFailure(CodePersist).WithDiagnostic("revoke others: " + err.Error()))
	}
	return httpx.Ok(struct{}{}, CodeSessionRevoked)
}

// --- backup codes ---

// generateBackupCodes returns N human-friendly one-time codes (plain, shown once) and their Argon2id
// hashes (stored). Each is 10 base32 chars (~50 bits) — enough entropy for a one-time recovery code.
func generateBackupCodes() (plain []string, hashes []string, err error) {
	plain = make([]string, 0, backupCodeN)
	hashes = make([]string, 0, backupCodeN)
	for i := 0; i < backupCodeN; i++ {
		raw := make([]byte, 7) // 7 bytes → 56 bits → 11+ base32 chars; trim to 10
		if _, err = rand.Read(raw); err != nil {
			return nil, nil, err
		}
		code := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw))[:10]
		h, herr := auth.HashSecret(code)
		if herr != nil {
			return nil, nil, herr
		}
		plain = append(plain, code)
		hashes = append(hashes, h)
	}
	return plain, hashes, nil
}

// ensure otp import is used (totp.Validate uses default opts; this keeps the otp import referenced if
// a future call needs explicit opts/digits). Kept intentionally.
var _ = otp.DigitsSix
