package config

import (
	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
)

// --- wire responses ---

// CallReasonView is the active-set projection served to the guest call sheet + owner report.
type CallReasonView struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	SortOrder int32  `json:"sortOrder"`
	IsSystem  bool   `json:"isSystem"`
}

// RateView is one currency's rate to the platform base (NGN), as a decimal string (no float loss).
type RateView struct {
	Base  string `json:"base"`
	Quote string `json:"quote"`
	Rate  string `json:"rate"` // decimal string, e.g. "1600.000000"
	AsOf  string `json:"asOf"`
}

// RatesView is the money/rates payload (RFC §4c.iii): the base currency + every currency's rate +
// each currency's display metadata, so the UI can convert and format without a float.
type RatesView struct {
	Base       string            `json:"base"`
	Currencies []CurrencyView    `json:"currencies"`
	Rates      []RateView        `json:"rates"`
}

type CurrencyView struct {
	Code       string `json:"code"`
	Symbol     string `json:"symbol"`
	Name       string `json:"name"`
	MinorUnits int32  `json:"minorUnits"`
}

// PublicConfigView is the app-boot payload (RFC §10, /config/public): default currency + any public
// feature flags the client needs before auth.
type PublicConfigView struct {
	DefaultCurrency string            `json:"defaultCurrency"`
	Flags           map[string]bool   `json:"flags"`
}

// RefDataView bundles the onboarding reference lists (types + geo states).
type RefDataView struct {
	RestaurantTypes []RefItem `json:"restaurantTypes"`
	States          []RefItem `json:"states"`
}

type RefItem struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// --- wire requests ---

type ReasonInput struct {
	Label     string `json:"label"`
	SortOrder int32  `json:"sortOrder"`
	Active    *bool  `json:"active"` // update only; nil keeps current
}

// --- mappers ---

func toReasonView(r db.CallReason) CallReasonView {
	return CallReasonView{ID: r.ID.String(), Label: r.Label, SortOrder: r.SortOrder, IsSystem: r.IsSystem}
}

func parseID(s string) (uuid.UUID, bool) {
	id, err := uuid.Parse(s)
	return id, err == nil
}
