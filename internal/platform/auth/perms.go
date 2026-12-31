package auth

// The 14-value RBAC permission enum (RFC §3d.v). Roles hold a subset; middleware RequirePerm
// gates a route on one. These strings are the contract — stored on roles, sent to the frontend,
// checked in middleware — so they never change once shipped.
const (
	PermTakeOrders      = "take-orders"
	PermTableCalls      = "table-calls"
	PermMarkServed      = "mark-served"
	PermEditOrders      = "edit-orders"
	PermCancelOrders    = "cancel-orders"
	PermCollectPayments = "collect-payments"
	PermPrintBills      = "print-bills"
	PermIssueRefunds    = "issue-refunds"
	PermSoldOut         = "sold-out"
	PermEditMenus       = "edit-menus"
	PermManageTables    = "manage-tables"
	PermViewReports     = "view-reports"
	PermManageStaff     = "manage-staff"
	PermManageBranches  = "manage-branches"
	PermRequestPayouts  = "request-payouts" // ask for a payout; an owner approves
)

// AllPerms is the full catalogue, served to the owner roles UI (GET /owner/permissions).
var AllPerms = []string{
	PermTakeOrders, PermTableCalls, PermMarkServed, PermEditOrders, PermCancelOrders,
	PermCollectPayments, PermPrintBills, PermIssueRefunds, PermSoldOut, PermEditMenus,
	PermManageTables, PermViewReports, PermManageStaff, PermManageBranches, PermRequestPayouts,
}

// OwnerPerms is every permission — the owner role holds all of them and can't be changed.
func OwnerPerms() []string {
	out := make([]string, len(AllPerms))
	copy(out, AllPerms)
	return out
}

// HasPerm reports whether a permission set contains p.
func HasPerm(perms []string, p string) bool {
	for _, x := range perms {
		if x == p {
			return true
		}
	}
	return false
}

// Audience values for the aud claim.
const (
	AudOwner    = "owner"
	AudStaff    = "staff"
	AudAdmin    = "admin"
	AudPartner  = "partner"  // referral partners (sprint 019 F2): their own sign-up/login/dashboard, never the restaurant app
	AudIdentity = "identity" // sprint 021: a short-lived post-OTP token that identifies the PERSON but carries no
	// business/role. Used only to list accesses (GET /auth/accesses) and to mint a per-access handoff code
	// (POST /auth/authorize) in direct-mode login. Never valid for any business-scoped route.
)

// --- Admin (platform operator) permissions (RFC §7a.i) ---
// A separate namespace from the business RBAC above: admin principals carry these on an aud:admin
// token. Admin roles (super_admin|support|finance_ops|read_only) map to a subset.
const (
	AdminPermConfig        = "admin:config"         // runtime flags/fees (§7b)
	AdminPermProviders     = "admin:providers"      // provider switching (§7c)
	AdminPermBusinesses    = "admin:businesses"     // suspend/reactivate/plan/impersonate (§7d.i)
	AdminPermUsers         = "admin:users"          // unlock/reset/deactivate (§7d.ii)
	AdminPermMoney         = "admin:money"          // ledger/payout/refund/webhook-replay (§7d.iii)
	AdminPermDashboards    = "admin:dashboards"     // ops dashboards + trace-a-code (§7e)
	AdminPermCallReasons   = "admin:call-reasons"   // manage platform call reasons
	AdminPermSupport       = "admin:support"        // the support inbox: read, reply, assign, note (C-07)
)

// AdminAllPerms is the full admin catalogue.
var AdminAllPerms = []string{
	AdminPermConfig, AdminPermProviders, AdminPermBusinesses, AdminPermUsers,
	AdminPermMoney, AdminPermDashboards, AdminPermCallReasons, AdminPermSupport,
}

// Admin roles.
const (
	AdminRoleSuper      = "super_admin"
	AdminRoleSupport    = "support"
	AdminRoleFinanceOps = "finance_ops"
	AdminRoleReadOnly   = "read_only"
)

// AdminRolePerms maps an admin role to its permission set (RFC §7a.i).
func AdminRolePerms(role string) []string {
	switch role {
	case AdminRoleSuper:
		out := make([]string, len(AdminAllPerms))
		copy(out, AdminAllPerms)
		return out
	case AdminRoleSupport:
		return []string{AdminPermBusinesses, AdminPermUsers, AdminPermDashboards, AdminPermCallReasons, AdminPermSupport}
	case AdminRoleFinanceOps:
		return []string{AdminPermMoney, AdminPermBusinesses, AdminPermDashboards}
	case AdminRoleReadOnly:
		return []string{AdminPermDashboards}
	default:
		return nil
	}
}
