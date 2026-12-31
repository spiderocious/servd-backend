package transactional

// Typed data per template. Each struct's fields are exactly the {{.X}} placeholders in its template
// (+ the embedded Common). A missing field is a compile error at the call site, so an email can't go
// out with a blank block. Money/dates arrive pre-formatted as display strings (the ledger/clock owns
// formatting; this package never does arithmetic).

// LineItem is one row on a receipt (17).
type LineItem struct {
	Qty       string
	Name      string
	Modifier  string // "" hides the sub-line
	LineTotal string
}

// RankedItem is one best-seller row (14).
type RankedItem struct {
	Rank   string
	Name   string
	Metric string // e.g. "38 sold"
}

// --- account / onboarding ---

type VerifyData struct {
	Common
	RestaurantName string
	Code           string
	Email          string
	VerifyURL      string
}

type AccountCreatedData struct {
	Common
	RestaurantName string
	DashboardURL   string
}

type WelcomeData struct {
	Common
	RestaurantName string
	TrialEndDate   string
	MenuURL        string
}

type StaffInviteData struct {
	Common
	RestaurantName     string
	RestaurantInitials string
	InvitedBy          string
	Role               string
	Permissions        []string
	Email              string
	AcceptURL          string
}

type SetupNudgeData struct {
	Common
	RestaurantName string
	TrialDaysLeft  string
	MenuURL        string
}

// --- trial / billing ---

type TrialEndingData struct {
	Common
	RestaurantName string
	StatOrders     string
	StatRevenue    string
	StatItems      string
	TrialEndDate   string
	BillingURL     string
}

type TrialLastDayData struct {
	Common
	RestaurantName string
	StatItems      string
	BillingURL     string
}

type SubscriptionStartedData struct {
	Common
	RestaurantName string
	PlanName       string
	Amount         string
	RenewalDate    string
	DashboardURL   string
}

type PaymentReceiptData struct {
	Common
	RestaurantName string
	PlanName       string
	Amount         string
	PeriodLabel    string
	Subtotal       string
	Vat            string
	VatRate        string
	Method         string
	PaidDate       string
	Reference      string
	RenewalDate    string
	InvoiceURL     string
}

type PaymentFailedData struct {
	Common
	RestaurantName string
	PlanName       string
	Amount         string
	FailReason     string
	RetryDate      string
	DowngradeDate  string
	BillingURL     string
}

type SubscriptionCancelledData struct {
	Common
	RestaurantName string
	AccessUntil    string
	BillingURL     string
}

type AiSnapUpsellData struct {
	Common
	RestaurantName string
	BillingURL     string
}

// --- product / security / guest ---

type DailySummaryData struct {
	Common
	RestaurantName string
	StatOrders     string
	StatRevenue    string
	StatAvgPrep    string
	SummaryDate    string
	SummaryLine    string
	TopItems       []RankedItem
	ReportsURL     string
}

type AiSnapReadyData struct {
	Common
	PhotoCount    string
	ItemCount     string
	CategoryCount string
	SizedCount    string
	AddonCount    string
	MenuURL       string
}

type NewSignInData struct {
	Common
	RestaurantName string
	Device         string
	Location       string
	SignInTime     string
	SecurityURL    string
}

type PayoutAccountChangedData struct {
	Common
	RestaurantName  string
	PreviousAccount string
	NewAccount      string
	ChangedBy       string
	ChangedAt       string
	SecurityURL     string
}

type GuestReceiptData struct {
	Common
	RestaurantName     string
	RestaurantInitials string
	TableLabel         string
	OrderRef           string
	Total              string
	PaymentMethod      string
	PaidAt             string
	Items              []LineItem
	Subtotal           string
	Vat                string
	VatRate            string
}

// --- existing plain-text sends, now designed ---

type PayoutConfirmOTPData struct {
	Common
	RestaurantName string
	Code           string
}

type SupportAckData struct {
	Common
	Reference string
	Message   string
}

type SupportReplyData struct {
	Common
	Reference       string
	AgentName       string
	Body            string
	ConversationURL string
}
