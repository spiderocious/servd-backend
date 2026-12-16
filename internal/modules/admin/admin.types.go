package admin

import (
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/audit"
	"servd/backend/internal/platform/codes"

	"github.com/google/uuid"
)

// --- auth ---

type LoginStartReq struct {
	Email string `json:"email" binding:"required,email"`
}

type LoginVerifyReq struct {
	Email string `json:"email" binding:"required,email"`
	Code  string `json:"code" binding:"required"`
}

// SessionView is returned on a successful OTP verify.
type SessionView struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
	Admin     AdminView `json:"admin"`
}

// AdminView is an operator as the console sees it.
type AdminView struct {
	ID         uuid.UUID  `json:"id"`
	Email      string     `json:"email"`
	Name       string     `json:"name"`
	Role       string     `json:"role"`
	Perms      []string   `json:"perms"`
	Active     bool       `json:"active"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastSeenAt *time.Time `json:"lastSeenAt,omitempty"`
}

// --- config / flags ---

type FlagView struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Label string `json:"label"`
}

type SetFlagReq struct {
	Key   string `json:"key" binding:"required"`
	Value string `json:"value"`
}

// --- providers ---

type ProviderView struct {
	Capability string   `json:"capability"`
	Active     string   `json:"active"`
	Available  []string `json:"available"`
}

type SwitchProviderReq struct {
	Capability string `json:"capability" binding:"required"`
	Name       string `json:"name" binding:"required"`
}

// --- businesses ---

type ListBusinessesQuery struct {
	Search string
	Status string
	Page   int
	Size   int
}

type BusinessRow struct {
	ID              uuid.UUID  `json:"id"`
	Name            string     `json:"name"`
	Slug            string     `json:"slug"`
	Status          string     `json:"status"`
	Currency        string     `json:"currency"`
	CreatedAt       time.Time  `json:"createdAt"`
	PlanCode        string     `json:"planCode,omitempty"`
	PlanName        string     `json:"planName,omitempty"`
	SubStatus       string     `json:"subscriptionStatus,omitempty"`
	SuspendedReason string     `json:"suspendedReason,omitempty"`
	SuspendedAt     *time.Time `json:"suspendedAt,omitempty"`
}

type BusinessPage struct {
	Items []BusinessRow `json:"items"`
	Total int64         `json:"total"`
	Page  int           `json:"page"`
	Size  int           `json:"size"`
}

type BusinessDetailView struct {
	ID              uuid.UUID  `json:"id"`
	Name            string     `json:"name"`
	Slug            string     `json:"slug"`
	Type            string     `json:"type,omitempty"`
	Status          string     `json:"status"`
	Currency        string     `json:"currency"`
	Timezone        string     `json:"timezone"`
	CreatedAt       time.Time  `json:"createdAt"`
	PlanCode        string     `json:"planCode,omitempty"`
	PlanName        string     `json:"planName,omitempty"`
	SubStatus       string     `json:"subscriptionStatus,omitempty"`
	SubCycle        string     `json:"subscriptionCycle,omitempty"`
	SubPeriodEnd    *time.Time `json:"currentPeriodEnd,omitempty"`
	SubTrialEndsAt  *time.Time `json:"trialEndsAt,omitempty"`
	SuspendedReason string     `json:"suspendedReason,omitempty"`
	SuspendedAt     *time.Time `json:"suspendedAt,omitempty"`
}

type SuspendReq struct {
	Reason string `json:"reason" binding:"required"`
}

// --- money ops ---

type AdminRefundReq struct {
	BusinessID  string `json:"businessId" binding:"required,uuid"`
	PaymentID   string `json:"paymentId" binding:"required,uuid"`
	AmountMinor int64  `json:"amountMinor"` // 0 = full refund
	Currency    string `json:"currency"`    // defaults NGN
	Reason      string `json:"reason"`
}

type AdminPayoutRetryReq struct {
	BusinessID string `json:"businessId" binding:"required,uuid"`
	PayoutID   string `json:"payoutId" binding:"required,uuid"`
}

// --- dashboards / trace ---

type DashboardView struct {
	BusinessesTotal     int64 `json:"businessesTotal"`
	BusinessesActive    int64 `json:"businessesActive"`
	BusinessesSuspended int64 `json:"businessesSuspended"`
	SubsTrialing        int64 `json:"subscriptionsTrialing"`
	SubsActive          int64 `json:"subscriptionsActive"`
	SubsPastDue         int64 `json:"subscriptionsPastDue"`
	PayoutsPending      int64 `json:"payoutsPending"`
	PayoutsProcessing   int64 `json:"payoutsProcessing"`
}

type CodeView struct {
	Identity   string `json:"identity"`
	MessageKey string `json:"messageKey"`
	Severity   string `json:"severity"`
	HTTPStatus int    `json:"httpStatus"`
	Message    string `json:"message"`
}

type AuditQuery struct {
	BusinessID string
	Action     string
	Limit      int64
}

type AuditView struct {
	ID         string         `json:"id"`
	BusinessID string         `json:"businessId,omitempty"`
	ActorID    string         `json:"actorId"`
	ActorRole  string         `json:"actorRole"`
	Action     string         `json:"action"`
	Details    map[string]any `json:"details,omitempty"`
	Where      string         `json:"where,omitempty"`
	At         time.Time      `json:"at"`
}

// --- operators ---

type CreateAdminReq struct {
	Email string `json:"email" binding:"required,email"`
	Name  string `json:"name"`
	Role  string `json:"role" binding:"required"`
}

type UpdateAdminReq struct {
	Role   *string `json:"role,omitempty"`
	Active *bool   `json:"active,omitempty"`
}

// --- mappers (row → wire) ---

func adminView(a db.AdminUser, perms []string) AdminView {
	return AdminView{
		ID: a.ID, Email: a.Email, Name: a.Name, Role: a.Role, Perms: perms,
		Active: a.Active, CreatedAt: a.CreatedAt, LastSeenAt: a.LastSeenAt,
	}
}

func businessRow(r db.AdminListBusinessesRow) BusinessRow {
	return BusinessRow{
		ID: r.ID, Name: r.Name, Slug: r.Slug, Status: r.Status, Currency: r.Currency,
		CreatedAt: r.CreatedAt,
		PlanCode:  deref(r.PlanCode), PlanName: deref(r.PlanName), SubStatus: deref(r.SubStatus),
		SuspendedReason: deref(r.SuspendedReason), SuspendedAt: r.SuspendedAt,
	}
}

func businessDetail(r db.AdminBusinessDetailRow) BusinessDetailView {
	return BusinessDetailView{
		ID: r.ID, Name: r.Name, Slug: r.Slug, Type: deref(r.Type), Status: r.Status,
		Currency: r.Currency, Timezone: r.Timezone, CreatedAt: r.CreatedAt,
		PlanCode: deref(r.PlanCode), PlanName: deref(r.PlanName), SubStatus: deref(r.SubStatus),
		SubCycle: deref(r.SubCycle), SubPeriodEnd: r.SubPeriodEnd, SubTrialEndsAt: r.SubTrialEndsAt,
		SuspendedReason: deref(r.SuspendedReason), SuspendedAt: r.SuspendedAt,
	}
}

func codeView(c codes.Code, message string) CodeView {
	return CodeView{
		Identity: c.Identity, MessageKey: c.MessageKey, Severity: string(c.Severity),
		HTTPStatus: c.HTTPStatus, Message: message,
	}
}

func auditView(e audit.Event) AuditView {
	return AuditView{
		ID: e.ID, BusinessID: e.BusinessID, ActorID: e.Actor.UserID, ActorRole: e.Actor.Role,
		Action: e.Action, Details: e.Details, Where: e.Where, At: e.At,
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
