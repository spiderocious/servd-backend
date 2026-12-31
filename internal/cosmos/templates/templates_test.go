package templates

import (
	"testing"

	"servd/backend/internal/cosmos/catalogue"
)

func has(t Template, p catalogue.Perm) bool {
	for _, x := range t.Permissions {
		if x == p {
			return true
		}
	}
	return false
}

func TestOwnerHoldsEveryRestaurantPermissionAndTheFloor(t *testing.T) {
	o, _ := Business("owner")
	for _, p := range []catalogue.Perm{catalogue.PermOrgAccountDelete, catalogue.PermTeamRolesCreate, catalogue.PermFinancePayoutsRequest, catalogue.PermBillingPlanChange, catalogue.PermAppOwnerOpen} {
		if !has(o, p) {
			t.Errorf("owner must hold %s", p)
		}
	}
}

func TestManagerIsEverythingButMoneyAndAccess(t *testing.T) {
	m, _ := Business("manager")
	must := []catalogue.Perm{catalogue.PermAppOwnerOpen, catalogue.PermAppWaiterOpen, catalogue.PermAppKitchenOpen, catalogue.PermOrderCancel, catalogue.PermPaymentRefund, catalogue.PermReportSummaryView, catalogue.PermMenuItemsUpdate, catalogue.PermCustomerList, catalogue.PermSessionClose}
	for _, p := range must {
		if !has(m, p) {
			t.Errorf("manager should hold %s", p)
		}
	}
	mustNot := []catalogue.Perm{catalogue.PermBillingPlanChange, catalogue.PermFinancePayoutsRequest, catalogue.PermFinancePayoutsApprove, catalogue.PermTaxList, catalogue.PermTaxUpdate, catalogue.PermTeamRolesCreate, catalogue.PermTeamStaffInvite, catalogue.PermOrgAccountDelete, catalogue.PermOrgProfileEdit}
	for _, p := range mustNot {
		if has(m, p) {
			t.Errorf("manager must NOT hold %s (money / access / taxes, D22-24, D22-30)", p)
		}
	}
}

func TestWaiterCanSeatAndClearButNotAdministerTables(t *testing.T) {
	w, _ := Business("waiter")
	for _, p := range []catalogue.Perm{catalogue.PermSessionOpen, catalogue.PermSessionClose, catalogue.PermCallAccept, catalogue.PermAppWaiterOpen} {
		if !has(w, p) {
			t.Errorf("waiter should hold %s (D22-23)", p)
		}
	}
	for _, p := range []catalogue.Perm{catalogue.PermTableCreate, catalogue.PermTableDelete, catalogue.PermTableBulkDelete, catalogue.PermAppKitchenOpen} {
		if has(w, p) {
			t.Errorf("waiter must NOT hold %s", p)
		}
	}
}

func TestKitchenAndCashier(t *testing.T) {
	k, _ := Business("kitchen")
	if !has(k, catalogue.PermAppKitchenOpen) || !has(k, catalogue.PermMenuAvailabilitySet) || has(k, catalogue.PermAppWaiterOpen) {
		t.Errorf("kitchen template wrong")
	}
	c, _ := Business("cashier")
	if !has(c, catalogue.PermPaymentRefund) || !has(c, catalogue.PermReportPaymentsView) || has(c, catalogue.PermOrderCancel) {
		t.Errorf("cashier template wrong")
	}
}

func TestOperatorRoles(t *testing.T) {
	s, _ := Platform("support")
	if has(s, catalogue.PermAdminOperatorsInvite) || has(s, catalogue.PermAdminMoneyTopUp) {
		t.Errorf("support must not hold operator management or money (F-031)")
	}
	sa, _ := Platform("super_admin")
	if !has(sa, catalogue.PermAdminOperatorsInvite) || !has(sa, catalogue.PermAdminMoneyTopUp) {
		t.Errorf("super admin holds everything")
	}
}
