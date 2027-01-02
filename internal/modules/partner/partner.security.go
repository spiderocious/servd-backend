package partner

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	neturl "net/url"
	"strings"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
)

const (
	partnerTotpIssuer = "Servd Partners"
	partnerBackupN    = 8
)

// --- security views (Settings → Security) ---

// SecurityStatusView powers the Security tab: whether 2FA is on, whether a payout PIN is set, and the
// login-alerts preference.
type SecurityStatusView struct {
	TwoFactorEnabled bool `json:"twoFactorEnabled"`
	LoginAlerts      bool `json:"loginAlerts"`
}

// TotpEnrolView is the staged (not-yet-active) secret + its provisioning URI (render as a QR).
type TotpEnrolView struct {
	Secret          string `json:"secret"`
	ProvisioningURI string `json:"provisioningUri"`
}

// TotpEnabledView returns the one-time backup codes, shown once (only hashes are stored).
type TotpEnabledView struct {
	BackupCodes []string `json:"backupCodes"`
}

// DeviceView is one signed-in device row.
type DeviceView struct {
	ID         string    `json:"id"`
	Label      string    `json:"label"`
	Location   string    `json:"location"`
	LastUsedAt time.Time `json:"lastUsedAt"`
	Current    bool      `json:"current"`
}

// --- token hashing (shared with the session authenticator) ---

// hashToken is the stable sha256 of an opaque partner token, used as the session key.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// deviceLabelFromUA builds a human device label from a User-Agent string, e.g. "macOS · Chrome".
// Best-effort substring sniffing — no external UA-parser dependency; unknown → "Unknown device".
func deviceLabelFromUA(ua string) string {
	if ua == "" {
		return "Unknown device"
	}
	os := osFromUA(ua)
	browser := browserFromUA(ua)
	switch {
	case os != "" && browser != "":
		return os + " · " + browser
	case browser != "":
		return browser
	case os != "":
		return os
	default:
		return "Unknown device"
	}
}

func osFromUA(ua string) string {
	switch {
	case strings.Contains(ua, "iPhone"):
		return "iPhone"
	case strings.Contains(ua, "iPad"):
		return "iPad"
	case strings.Contains(ua, "Android"):
		return "Android"
	case strings.Contains(ua, "Mac OS X"), strings.Contains(ua, "Macintosh"):
		return "Mac"
	case strings.Contains(ua, "Windows"):
		return "Windows PC"
	case strings.Contains(ua, "Linux"):
		return "Linux"
	default:
		return ""
	}
}

func browserFromUA(ua string) string {
	switch {
	case strings.Contains(ua, "Edg/"):
		return "Edge"
	case strings.Contains(ua, "OPR/"), strings.Contains(ua, "Opera"):
		return "Opera"
	case strings.Contains(ua, "Chrome/"):
		return "Chrome"
	case strings.Contains(ua, "Firefox/"):
		return "Firefox"
	case strings.Contains(ua, "Safari/"):
		return "Safari"
	default:
		return ""
	}
}

// --- 2FA (TOTP), mirroring the identity module's two-phase enrol ---

// SecurityStatus reports the Security tab's toggle states.
func (s *service) SecurityStatus(ctx context.Context, partnerID uuid.UUID) httpx.ServiceResult[SecurityStatusView] {
	cred, has, err := s.repo.GetCredentials(ctx, partnerID)
	if err != nil {
		return persist[SecurityStatusView]("get credentials", err)
	}
	p, found, err := s.repo.GetPartner(ctx, partnerID)
	if err != nil {
		return persist[SecurityStatusView]("get partner", err)
	}
	if !found {
		return fail[SecurityStatusView](CodeNotFound)
	}
	return httpx.Ok(SecurityStatusView{
		TwoFactorEnabled: has && cred.TotpSecret != nil && *cred.TotpSecret != "" && cred.EnabledAt != nil,
		LoginAlerts:      p.LoginAlerts,
	}, CodeSecurityStatus)
}

// EnrolTotp stages a fresh secret and returns it + the provisioning URI. Not active until VerifyTotp.
func (s *service) EnrolTotp(ctx context.Context, partnerID uuid.UUID, accountLabel string) httpx.ServiceResult[TotpEnrolView] {
	key, err := totp.Generate(totp.GenerateOpts{Issuer: partnerTotpIssuer, AccountName: accountLabel})
	if err != nil {
		return persist[TotpEnrolView]("totp generate", err)
	}
	if err := s.repo.StageTotpSecret(ctx, partnerID, key.Secret()); err != nil {
		return persist[TotpEnrolView]("stage totp", err)
	}
	return httpx.Ok(TotpEnrolView{Secret: key.Secret(), ProvisioningURI: key.URL()}, CodeTotpEnrolled)
}

// VerifyTotp activates 2FA: checks the code against the STAGED secret, then writes backup codes (which
// marks it enabled). Returns the one-time backup codes.
func (s *service) VerifyTotp(ctx context.Context, partnerID uuid.UUID, code string) httpx.ServiceResult[TotpEnabledView] {
	cred, has, err := s.repo.GetCredentials(ctx, partnerID)
	if err != nil {
		return persist[TotpEnabledView]("get credentials", err)
	}
	if !has || cred.TotpSecret == nil || *cred.TotpSecret == "" {
		return fail[TotpEnabledView](CodeTotpNotEnrolling)
	}
	if cred.EnabledAt != nil {
		return fail[TotpEnabledView](CodeTotpNotEnrolling) // already enabled
	}
	if !totp.Validate(strings.TrimSpace(code), *cred.TotpSecret) {
		return fail[TotpEnabledView](CodeTotpWrong)
	}
	plain, hashes, err := generatePartnerBackupCodes()
	if err != nil {
		return persist[TotpEnabledView]("backup codes", err)
	}
	if err := s.repo.EnableTotp(ctx, partnerID, hashes); err != nil {
		return persist[TotpEnabledView]("enable totp", err)
	}
	return httpx.Ok(TotpEnabledView{BackupCodes: plain}, CodeTotpEnabled)
}

// DisableTotp turns 2FA off. Requires proof — a current TOTP code or an unused backup code — so a
// stolen session alone can't silently remove it.
func (s *service) DisableTotp(ctx context.Context, partnerID uuid.UUID, code string) httpx.ServiceResult[struct{}] {
	cred, has, err := s.repo.GetCredentials(ctx, partnerID)
	if err != nil {
		return persist[struct{}]("get credentials", err)
	}
	if !has || cred.TotpSecret == nil || *cred.TotpSecret == "" || cred.EnabledAt == nil {
		return fail[struct{}](CodeTotpNotEnabled)
	}
	if !provePartnerTotp(cred, strings.TrimSpace(code)) {
		return fail[struct{}](CodeTotpWrong)
	}
	if err := s.repo.DisableTotp(ctx, partnerID); err != nil {
		return persist[struct{}]("disable totp", err)
	}
	return httpx.Ok(struct{}{}, CodeTotpDisabled)
}

// provePartnerTotp checks a current TOTP code, then falls back to an unused backup code.
func provePartnerTotp(cred db.PartnerCredential, code string) bool {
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

func generatePartnerBackupCodes() (plain []string, hashes []string, err error) {
	plain = make([]string, 0, partnerBackupN)
	hashes = make([]string, 0, partnerBackupN)
	for i := 0; i < partnerBackupN; i++ {
		raw := make([]byte, 7)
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

// --- login alerts + logo ---

func (s *service) SetLoginAlerts(ctx context.Context, partnerID uuid.UUID, enabled bool) httpx.ServiceResult[SecurityStatusView] {
	if err := s.repo.SetLoginAlerts(ctx, partnerID, enabled); err != nil {
		return persist[SecurityStatusView]("set login alerts", err)
	}
	return s.SecurityStatus(ctx, partnerID)
}

func (s *service) SetLogo(ctx context.Context, partnerID uuid.UUID, url string) httpx.ServiceResult[PartnerView] {
	// http(s) links only: a javascript:/data: logo would run in the apps that render it (QA PT-14).
	if u := strings.TrimSpace(url); u != "" {
		if pu, err := neturl.Parse(u); err != nil || (pu.Scheme != "https" && pu.Scheme != "http") || pu.Host == "" || len(u) > 1000 {
			return failFields[PartnerView](CodeValidation, map[string]string{"logoUrl": "must be an http(s) link"})
		}
	}
	if err := s.repo.SetLogo(ctx, partnerID, strings.TrimSpace(url)); err != nil {
		return persist[PartnerView]("set logo", err)
	}
	p, found, err := s.repo.GetPartner(ctx, partnerID)
	if err != nil {
		return persist[PartnerView]("get partner", err)
	}
	if !found {
		return fail[PartnerView](CodeNotFound)
	}
	return httpx.Ok(partnerToView(p), CodeLogoSet)
}

// --- signed-in devices (sessions) ---

// RecordSession is called by the login flow (same tx is not required): it stores the session keyed by
// the token hash, and — when login alerts are on and the device is new — would notify the partner.
func (s *service) RecordSession(ctx context.Context, partnerID uuid.UUID, token, deviceLabel string, ip, location *string) error {
	seen, err := s.repo.SeenDevice(ctx, partnerID, deviceLabel)
	if err != nil {
		return err
	}
	if _, err := s.repo.CreateSession(ctx, partnerID, hashToken(token), deviceLabel, ip, location); err != nil {
		return err
	}
	if !seen {
		p, found, perr := s.repo.GetPartner(ctx, partnerID)
		if perr == nil && found && p.LoginAlerts && s.alerter != nil {
			// Best-effort new-device alert; a send failure must not block login.
			loc := ""
			if location != nil {
				loc = *location
			}
			_ = s.alerter.NewDeviceLogin(ctx, p.Email, p.Name, deviceLabel, loc)
		}
	}
	return nil
}

// ListDevices returns the partner's active sessions, flagging the one the current token belongs to.
func (s *service) ListDevices(ctx context.Context, partnerID uuid.UUID, currentToken string) httpx.ServiceResult[[]DeviceView] {
	rows, err := s.repo.ListSessions(ctx, partnerID)
	if err != nil {
		return persist[[]DeviceView]("list sessions", err)
	}
	currentHash := hashToken(currentToken)
	out := make([]DeviceView, 0, len(rows))
	for _, r := range rows {
		loc := ""
		if r.Location != nil {
			loc = *r.Location
		}
		out = append(out, DeviceView{
			ID:         r.ID.String(),
			Label:      r.DeviceLabel,
			Location:   loc,
			LastUsedAt: r.LastUsedAt,
			Current:    r.TokenHash == currentHash,
		})
	}
	return httpx.Ok(out, CodeDevicesListed)
}

func (s *service) SignOutDevice(ctx context.Context, partnerID, sessionID uuid.UUID) httpx.ServiceResult[struct{}] {
	if err := s.repo.RevokeSession(ctx, partnerID, sessionID); err != nil {
		return persist[struct{}]("revoke session", err)
	}
	return httpx.Ok(struct{}{}, CodeDeviceSignedOut)
}

func (s *service) SignOutOtherDevices(ctx context.Context, partnerID uuid.UUID, currentToken string) httpx.ServiceResult[struct{}] {
	if err := s.repo.RevokeOtherSessions(ctx, partnerID, hashToken(currentToken)); err != nil {
		return persist[struct{}]("revoke other sessions", err)
	}
	return httpx.Ok(struct{}{}, CodeDeviceSignedOut)
}
