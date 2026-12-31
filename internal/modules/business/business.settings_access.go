package business

import (
	"servd/backend/internal/cosmos/catalogue"
)

// settingsGroupPerm says which permission edits each group of settings (sprint 022 section 3.2): one PUT
// saves the whole preferences object, so the server checks, group by group, whether anything CHANGED and, if
// so, whether the caller may edit that group. An unchanged group never needs a permission.
func changedGroups(old, nw Preferences) []catalogue.Perm {
	var need []catalogue.Perm
	add := func(changed bool, p catalogue.Perm) {
		if changed {
			need = append(need, p)
		}
	}
	add(old.AutoAccept != nw.AutoAccept || old.PrintTicket != nw.PrintTicket || old.PrepTime != nw.PrepTime,
		catalogue.PermOrgSettingsKitchenEdit)
	add(old.ShowPrep != nw.ShowPrep || old.Tips != nw.Tips || old.DefaultTip != nw.DefaultTip || old.ShowSoldOut != nw.ShowSoldOut ||
		old.ShowPricesWithTaxIncluded != nw.ShowPricesWithTaxIncluded || old.RoundTaxToNearestNaira != nw.RoundTaxToNearestNaira ||
		old.PrintTaxNumbersOnReceipts != nw.PrintTaxNumbersOnReceipts,
		catalogue.PermOrgSettingsGuestMenuEdit)
	add(old.Sound != nw.Sound || old.SoundName != nw.SoundName || old.Repeat != nw.Repeat || old.FlagLate != nw.FlagLate ||
		old.LateAfter != nw.LateAfter || old.Emails != nw.Emails || old.PayoutAlerts != nw.PayoutAlerts,
		catalogue.PermOrgSettingsNotificationsEdit)
	add(old.ManagerApprovalForRefunds != nw.ManagerApprovalForRefunds || old.LockRegisterWhenIdle != nw.LockRegisterWhenIdle ||
		old.NewDeviceAlerts != nw.NewDeviceAlerts,
		catalogue.PermOrgSettingsOrdersEdit)
	add(old.AutoPayouts != nw.AutoPayouts || old.PayoutSchedule != nw.PayoutSchedule || old.MinPayout != nw.MinPayout ||
		old.PayoutApprover != nw.PayoutApprover,
		catalogue.PermFinanceAutoPayoutEdit)
	add(old.ManagersCanRequestPayouts != nw.ManagersCanRequestPayouts, catalogue.PermSettingsPayoutsManagersRequest)
	return need
}
