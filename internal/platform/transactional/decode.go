package transactional

import (
	"encoding/json"
	"fmt"
)

// decodeData unmarshals the envelope's raw data into the typed struct for emailKind, then injects the
// per-send Common fields (asset host + site URL) from cfg. Returns the struct ready for Render. An
// unknown kind or a bad shape is an error (the dispatcher logs + fails, never sends a blank mail).
func decodeData(emailKind string, raw json.RawMessage, cfg Config) (any, error) {
	withCommon := func(c *Common) { c.AssetBase = cfg.AssetBase; c.SiteURL = cfg.SiteURL }

	switch emailKind {
	case "01-verify-email":
		var d VerifyData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "02-welcome":
		var d WelcomeData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "03-staff-invite":
		var d StaffInviteData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "04-trial-ending":
		var d TrialEndingData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "05-password-reset":
		// kept on disk, not wired — but render support for completeness/tests.
		var d struct {
			Common
			ResetURL string
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "06-new-sign-in":
		var d NewSignInData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "07-setup-nudge":
		var d SetupNudgeData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "08-trial-last-day":
		var d TrialLastDayData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "09-subscription-started":
		var d SubscriptionStartedData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "10-payment-receipt":
		var d PaymentReceiptData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "11-payment-failed":
		var d PaymentFailedData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "12-subscription-cancelled":
		var d SubscriptionCancelledData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "13-aisnap-upsell":
		var d AiSnapUpsellData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "14-daily-summary":
		var d DailySummaryData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "15-aisnap-ready":
		var d AiSnapReadyData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "16-payout-account-changed":
		var d PayoutAccountChangedData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "17-guest-receipt":
		var d GuestReceiptData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "18-account-created":
		var d AccountCreatedData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "19-payout-confirm-otp":
		var d PayoutConfirmOTPData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "20-support-ack":
		var d SupportAckData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	case "21-support-reply":
		var d SupportReplyData
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		withCommon(&d.Common)
		return d, nil
	}
	return nil, fmt.Errorf("transactional: unknown email kind %q", emailKind)
}
