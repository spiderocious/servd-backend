package transactional

import "strings"

// Sample fixtures power both the golden-render tests and the screenshot harness (cmd/mailsample). They
// are representative, not real data. SampleCommon is the base every fixture embeds.
var sampleCommon = Common{AssetBase: "https://getservd.io/email", SiteURL: "https://getservd.io", Name: "Amaka"}

// Sample returns the representative data struct for a template stem (nil if unknown).
func Sample(kind string) any {
	c := sampleCommon
	switch kind {
	case "01-verify-email":
		return VerifyData{Common: c, RestaurantName: "Ofada House", Code: "482 913", Email: "amaka@ofadahouse.ng", VerifyURL: "https://accounts.getservd.io/verify?t=abc"}
	case "02-welcome":
		return WelcomeData{Common: c, RestaurantName: "Ofada House", TrialEndDate: "3 January", MenuURL: "https://owner.getservd.io/menu/add"}
	case "03-staff-invite":
		return StaffInviteData{Common: Common{AssetBase: c.AssetBase, SiteURL: c.SiteURL, Name: "Chidi"}, RestaurantName: "Ofada House", RestaurantInitials: "OH", InvitedBy: "Amaka Okafor", Role: "Kitchen", Email: "chidi@ofadahouse.ng", AcceptURL: "https://accounts.getservd.io/accept?t=abc", Permissions: []string{"See new orders the moment they come in", "Move orders from preparing to ready", "Mark menu items as sold out"}}
	case "04-trial-ending":
		return TrialEndingData{Common: c, RestaurantName: "Ofada House", StatOrders: "214", StatRevenue: "₦1.28m", StatItems: "46", TrialEndDate: "3 January", BillingURL: "https://owner.getservd.io/settings/billing"}
	case "05-password-reset":
		return struct {
			Common
			ResetURL string
		}{Common: c, ResetURL: "https://accounts.getservd.io/reset?t=abc"}
	case "06-new-sign-in":
		return NewSignInData{Common: c, RestaurantName: "Ofada House", Device: "Chrome on Windows", Location: "Ikeja, Lagos", SignInTime: "20 Dec, 6:42pm", SecurityURL: "https://owner.getservd.io/settings/security"}
	case "07-setup-nudge":
		return SetupNudgeData{Common: c, RestaurantName: "Ofada House", TrialDaysLeft: "13", MenuURL: "https://owner.getservd.io/menu/add"}
	case "08-trial-last-day":
		return TrialLastDayData{Common: c, RestaurantName: "Ofada House", StatItems: "46", BillingURL: "https://owner.getservd.io/settings/billing"}
	case "09-subscription-started":
		return SubscriptionStartedData{Common: c, RestaurantName: "Ofada House", PlanName: "Monthly", Amount: "₦25,000", RenewalDate: "3 Feb", DashboardURL: "https://owner.getservd.io/dashboard"}
	case "10-payment-receipt":
		return PaymentReceiptData{Common: c, RestaurantName: "Ofada House", PlanName: "Monthly", Amount: "₦25,000", PeriodLabel: "3 Jan – 2 Feb 2027", Subtotal: "₦23,256", Vat: "₦1,744", VatRate: "7.5%", Method: "Card ending 4417", PaidDate: "3 January 2027", Reference: "SRV-01042", RenewalDate: "3 February", InvoiceURL: "https://owner.getservd.io/settings/billing/invoices/SRV-01042"}
	case "11-payment-failed":
		return PaymentFailedData{Common: c, RestaurantName: "Ofada House", PlanName: "Monthly", Amount: "₦25,000", FailReason: "insufficient funds", RetryDate: "6 January", DowngradeDate: "10 January", BillingURL: "https://owner.getservd.io/settings/billing"}
	case "12-subscription-cancelled":
		return SubscriptionCancelledData{Common: c, RestaurantName: "Ofada House", AccessUntil: "2 February", BillingURL: "https://owner.getservd.io/settings/billing"}
	case "13-aisnap-upsell":
		return AiSnapUpsellData{Common: c, RestaurantName: "Ofada House", BillingURL: "https://owner.getservd.io/settings/billing"}
	case "14-daily-summary":
		return DailySummaryData{Common: c, RestaurantName: "Ofada House", StatOrders: "42", StatRevenue: "₦386,400", StatAvgPrep: "14 min", SummaryDate: "Saturday, 19 December", SummaryLine: "+12% orders compared with the same day last week. Busiest hour was 7–8pm, and Table 4 ordered the most.", ReportsURL: "https://owner.getservd.io/reports", TopItems: []RankedItem{{"1", "Ofada rice and ayamase", "38 sold"}, {"2", "Asun", "26 sold"}, {"3", "Zobo (large)", "24 sold"}}}
	case "15-aisnap-ready":
		return AiSnapReadyData{Common: c, PhotoCount: "3", ItemCount: "46", CategoryCount: "5", SizedCount: "12", AddonCount: "8", MenuURL: "https://owner.getservd.io/menu/ai-snap/review"}
	case "16-payout-account-changed":
		return PayoutAccountChangedData{Common: c, RestaurantName: "Ofada House", PreviousAccount: "GTBank ••••2210", NewAccount: "Access Bank ••••8841", ChangedBy: "Amaka Okafor", ChangedAt: "20 Dec, 6:40pm", SecurityURL: "https://owner.getservd.io/settings/payouts"}
	case "17-guest-receipt":
		return GuestReceiptData{Common: Common{AssetBase: c.AssetBase, SiteURL: c.SiteURL}, RestaurantName: "Ofada House", RestaurantInitials: "OH", TableLabel: "Table 7", OrderRef: "#1048", Total: "₦20,318", PaymentMethod: "bank transfer", PaidAt: "20 Dec, 8:14pm", Subtotal: "₦18,900", Vat: "₦1,418", VatRate: "7.5%", Items: []LineItem{{"2", "Ofada rice and ayamase", "Premium · extra plantain", "₦12,000"}, {"1", "Peppered snail", "Standard", "₦4,500"}, {"2", "Zobo", "Large", "₦2,400"}}}
	case "18-account-created":
		return AccountCreatedData{Common: c, RestaurantName: "Ofada House", DashboardURL: "https://owner.getservd.io/dashboard"}
	case "19-payout-confirm-otp":
		return PayoutConfirmOTPData{Common: c, RestaurantName: "Ofada House", Code: "734 192"}
	case "20-support-ack":
		return SupportAckData{Common: c, Reference: "SP-7281", Message: "The QR code for table 4 won't scan — guests can't open the menu."}
	case "21-support-reply":
		return SupportReplyData{Common: c, Reference: "SP-7281", AgentName: "Tunde", Body: "Hi Amaka — we've regenerated the QR for table 4. Please reprint it from Tables › Table 4 and let us know if it still fails.", ConversationURL: "https://owner.getservd.io/more"}
	}
	return nil
}

// SampleVariants returns extra named cases for a template that has meaningful variant renders (edge or
// alternate states) — used by the screenshot harness so every case has a snapshot. Key is a suffix for
// the file name (e.g. "empty", "long"). A template with no variants returns nil.
func SampleVariants(kind string) map[string]any {
	long := strings.Repeat("Mamma's Ofada & Ayamase Kitchen ", 2)
	c := sampleCommon
	switch kind {
	case "14-daily-summary":
		return map[string]any{
			"empty": DailySummaryData{Common: c, RestaurantName: "Ofada House", StatOrders: "0", StatRevenue: "₦0", StatAvgPrep: "—", SummaryDate: "Monday, 1 January", SummaryLine: "A quiet day — no orders yet.", ReportsURL: "https://owner.getservd.io/reports", TopItems: nil},
		}
	case "17-guest-receipt":
		return map[string]any{
			"single-item": GuestReceiptData{Common: Common{AssetBase: c.AssetBase, SiteURL: c.SiteURL}, RestaurantName: "Ofada House", RestaurantInitials: "OH", TableLabel: "Table 7", OrderRef: "#1049", Total: "₦7,200", PaymentMethod: "card", PaidAt: "20 Dec, 9:02pm", Subtotal: "₦6,698", Vat: "₦502", VatRate: "7.5%", Items: []LineItem{{"1", "Jollof rice & chicken", "", "₦7,200"}}},
		}
	case "03-staff-invite":
		return map[string]any{
			"waiter": StaffInviteData{Common: Common{AssetBase: c.AssetBase, SiteURL: c.SiteURL, Name: "Bisi"}, RestaurantName: "Ofada House", RestaurantInitials: "OH", InvitedBy: "Amaka Okafor", Role: "Waiter", Email: "bisi@ofadahouse.ng", AcceptURL: "https://accounts.getservd.io/accept?t=xyz", Permissions: []string{"Take orders at the table", "Call the kitchen for a table", "Mark a table as paid"}},
		}
	case "04-trial-ending":
		return map[string]any{
			"long-name": TrialEndingData{Common: Common{AssetBase: c.AssetBase, SiteURL: c.SiteURL, Name: "Chukwuemeka"}, RestaurantName: long, StatOrders: "1,284", StatRevenue: "₦4.2m", StatItems: "128", TrialEndDate: "3 January", BillingURL: "https://owner.getservd.io/settings/billing"},
		}
	}
	return nil
}
