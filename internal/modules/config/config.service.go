package config

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

// service serves server-owned reference data (RFC §3j) and the money/rates payload (§4c). The
// active call-reason set is Redis-cached so the guest sheet and owner report read ONE source and
// always agree (resolves the guest-vs-report disagreement, 1g.v); writes bust the cache.
type service struct {
	repo     Repository
	rdb      *goredis.Client
	cacheTTL time.Duration
	baseCurrency string
}

// NewService assembles the config service.
func NewService(repo Repository, rdb *goredis.Client, baseCurrency string) *service {
	if baseCurrency == "" {
		baseCurrency = "NGN"
	}
	return &service{repo: repo, rdb: rdb, cacheTTL: 5 * time.Minute, baseCurrency: baseCurrency}
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

func reasonsCacheKey(businessID uuid.UUID) string { return "cfg:callreasons:" + businessID.String() }

// ActiveCallReasons returns the active reason set for a business — its own rows if it has any,
// else the platform defaults — Redis-cached. This is the cross-module seam the call module uses.
func (s *service) ActiveCallReasons(ctx context.Context, businessID uuid.UUID) ([]CallReasonView, error) {
	key := reasonsCacheKey(businessID)
	if raw, err := s.rdb.Get(ctx, key).Bytes(); err == nil {
		var cached []CallReasonView
		if json.Unmarshal(raw, &cached) == nil {
			return cached, nil
		}
	}
	own, err := s.repo.ListBusinessCallReasons(ctx, businessID)
	if err != nil {
		return nil, err
	}
	rows := own
	if len(rows) == 0 {
		rows, err = s.repo.ListPlatformCallReasons(ctx)
		if err != nil {
			return nil, err
		}
	}
	out := make([]CallReasonView, 0, len(rows))
	for _, r := range rows {
		out = append(out, toReasonView(r))
	}
	if b, err := json.Marshal(out); err == nil {
		s.rdb.Set(ctx, key, b, s.cacheTTL)
	}
	return out, nil
}

func (s *service) bustReasons(ctx context.Context, businessID uuid.UUID) {
	s.rdb.Del(ctx, reasonsCacheKey(businessID))
}

// GetCallReasons is the public/owner read.
func (s *service) GetCallReasons(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]CallReasonView] {
	out, err := s.ActiveCallReasons(ctx, businessID)
	if err != nil {
		return persist[[]CallReasonView]("call reasons", err)
	}
	return httpx.Ok(out, CodeCallReasons)
}

// CreateCallReason adds a business-scoped reason (admin/owner console). Busts the cache.
func (s *service) CreateCallReason(ctx context.Context, businessID uuid.UUID, in ReasonInput) httpx.ServiceResult[CallReasonView] {
	label := strings.TrimSpace(in.Label)
	if label == "" {
		return httpx.Err[CallReasonView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"label": "required"}))
	}
	row, err := s.repo.CreateCallReason(ctx, &businessID, label, in.SortOrder)
	if err != nil {
		return persist[CallReasonView]("create reason", err)
	}
	s.bustReasons(ctx, businessID)
	return httpx.Ok(toReasonView(row), CodeReasonSaved)
}

// UpdateCallReason edits a reason's label/active/order. A platform-default (business-less, system)
// reason can't be edited by a business — it may only deactivate its own copy; so updates target
// business-owned rows. Busts the cache.
func (s *service) UpdateCallReason(ctx context.Context, businessID, reasonID uuid.UUID, in ReasonInput) httpx.ServiceResult[CallReasonView] {
	row, found, err := s.repo.GetCallReason(ctx, reasonID)
	if err != nil {
		return persist[CallReasonView]("get reason", err)
	}
	if !found || !row.BusinessID.Valid || uuid.UUID(row.BusinessID.Bytes) != businessID {
		return fail[CallReasonView](CodeReasonNotFound)
	}
	label := strings.TrimSpace(in.Label)
	if label == "" {
		label = row.Label
	}
	active := row.Active
	if in.Active != nil {
		active = *in.Active
	}
	updated, err := s.repo.UpdateCallReason(ctx, reasonID, label, active, in.SortOrder)
	if err != nil {
		return persist[CallReasonView]("update reason", err)
	}
	s.bustReasons(ctx, businessID)
	return httpx.Ok(toReasonView(updated), CodeReasonUpdated)
}

// RemoveCallReason soft-deletes (deactivates) a business's reason. A system/default reason is not
// removable (deactivate the business copy instead). Busts the cache.
func (s *service) RemoveCallReason(ctx context.Context, businessID, reasonID uuid.UUID) httpx.ServiceResult[struct{}] {
	row, found, err := s.repo.GetCallReason(ctx, reasonID)
	if err != nil {
		return persist[struct{}]("get reason", err)
	}
	if !found || !row.BusinessID.Valid || uuid.UUID(row.BusinessID.Bytes) != businessID {
		return fail[struct{}](CodeReasonNotFound)
	}
	if row.IsSystem {
		return fail[struct{}](CodeSystemReasonLocked)
	}
	if err := s.repo.DeactivateCallReason(ctx, reasonID); err != nil {
		return persist[struct{}]("deactivate reason", err)
	}
	s.bustReasons(ctx, businessID)
	return httpx.Ok(struct{}{}, CodeReasonRemoved)
}

// Rates assembles the money/rates payload (§4c): base currency + rate of each currency to base +
// display metadata. Rates are stored as parts-per-million integers; rendered as a decimal string
// so no float ever touches money.
func (s *service) Rates(ctx context.Context) httpx.ServiceResult[RatesView] {
	currencies, err := s.repo.ListCurrencies(ctx)
	if err != nil {
		return persist[RatesView]("currencies", err)
	}
	rates, err := s.repo.ListExchangeRates(ctx)
	if err != nil {
		return persist[RatesView]("rates", err)
	}
	cv := make([]CurrencyView, 0, len(currencies))
	for _, c := range currencies {
		cv = append(cv, CurrencyView{Code: c.Code, Symbol: c.Symbol, Name: c.Name, MinorUnits: c.MinorUnits})
	}
	rv := make([]RateView, 0, len(rates))
	for _, r := range rates {
		rv = append(rv, RateView{
			Base: r.BaseCode, Quote: r.QuoteCode, Rate: ppmToDecimal(r.RatePpm), AsOf: r.AsOf.UTC().Format(time.RFC3339),
		})
	}
	return httpx.Ok(RatesView{Base: s.baseCurrency, Currencies: cv, Rates: rv}, CodeRates)
}

// Public is the app-boot payload: default currency + public flags (none yet; room to grow).
func (s *service) Public(ctx context.Context) httpx.ServiceResult[PublicConfigView] {
	return httpx.Ok(PublicConfigView{DefaultCurrency: s.baseCurrency, Flags: map[string]bool{}}, CodePublic)
}

// RefData returns onboarding lists (restaurant types + states).
func (s *service) RefData(ctx context.Context) httpx.ServiceResult[RefDataView] {
	types, err := s.repo.ListRestaurantTypes(ctx)
	if err != nil {
		return persist[RefDataView]("types", err)
	}
	states, err := s.repo.ListGeoStates(ctx)
	if err != nil {
		return persist[RefDataView]("states", err)
	}
	tv := make([]RefItem, 0, len(types))
	for _, t := range types {
		tv = append(tv, RefItem{Code: t.Code, Label: t.Label})
	}
	sv := make([]RefItem, 0, len(states))
	for _, g := range states {
		sv = append(sv, RefItem{Code: g.Code, Label: g.Name})
	}
	return httpx.Ok(RefDataView{RestaurantTypes: tv, States: sv}, CodeRefData)
}

// ppmToDecimal renders a parts-per-million integer as a fixed 6-dp decimal string (integer math,
// no float). 1600000000 → "1600.000000".
func ppmToDecimal(ppm int64) string {
	neg := ppm < 0
	if neg {
		ppm = -ppm
	}
	whole := ppm / 1_000_000
	frac := ppm % 1_000_000
	s := fmt.Sprintf("%d.%06d", whole, frac)
	if neg {
		s = "-" + s
	}
	return s
}

var _ Service = (*service)(nil)
