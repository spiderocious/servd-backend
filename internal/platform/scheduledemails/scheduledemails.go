// Package scheduledemails is the worker-side tick that fires the time-based transactional emails
// (sprint 019 F4): trial ending (04), trial last day (08), and the empty-menu setup nudge (07). Each
// tick runs a small set of "who is due" queries and enqueues an email.send event per recipient; the
// sent-log dedupe_key (e.g. "04-trial-ending:<businessId>:<date>") keeps a daily tick from re-sending.
//
// Scheduled emails that need data this schema does not yet carry are deliberately left for a follow-up:
//   - 14 daily-summary needs a per-owner notifications-preference flag (opt-in) + the stats/best-sellers
//     aggregate; the aggregate (RestaurantStats) lives here and is ready, the pref column is not.
//   - 13 aisnap-upsell needs an "owner has never used AI Snap" signal.
//
// Both are noted so a later pass slots them into the same Tick without new plumbing.
package scheduledemails

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/transactional"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Runner fires the due scheduled emails. One per worker process; call Tick on an interval (daily is
// enough — the dedupe keys make a more frequent tick safe/idempotent).
type Runner struct {
	pool *pgxpool.Pool
	cfg  transactional.Config
	log  *slog.Logger
	now  func() time.Time
}

func New(pool *pgxpool.Pool, cfg transactional.Config, log *slog.Logger) *Runner {
	return &Runner{pool: pool, cfg: cfg, log: log, now: time.Now}
}

// Tick runs every due-query once and enqueues the emails. Returns the number of emails enqueued. A
// per-query error is logged and the tick continues (one bad query must not starve the others).
func (r *Runner) Tick(ctx context.Context) (int, error) {
	log := logging.FromContext(ctx, r.log)
	total := 0
	total += r.trialEnding(ctx, log)
	total += r.trialLastDay(ctx, log)
	total += r.setupNudge(ctx, log)
	total += r.dailySummary(ctx, log)
	total += r.aiSnapUpsell(ctx, log)
	return total, nil
}

// dailySummary (14): owners who have the daily-summary email on (settings.emails.daily, default on).
// Sent once per owner per day (dedupe key carries the date). Carries yesterday's stats + top items.
func (r *Runner) dailySummary(ctx context.Context, log *slog.Logger) int {
	rows, err := r.pool.Query(ctx, `
		SELECT s.business_id, b.name, u.name, u.email
		FROM businesses b
		JOIN subscriptions s ON s.business_id = b.id
		JOIN users u ON u.business_id = b.id
		JOIN roles rr ON rr.id = u.role_id AND rr.kind = 'owner'
		LEFT JOIN business_settings st ON st.business_id = b.id
		WHERE u.status = 'active' AND u.email IS NOT NULL
		  AND COALESCE((st.settings -> 'emails' ->> 'daily')::boolean, true)`)
	if err != nil {
		log.Warn("scheduled: daily-summary query failed", "err", err.Error())
		return 0
	}
	defer rows.Close()
	today := r.now().Format("2006-01-02")
	type row struct {
		bid                     uuid.UUID
		restaurant, owner, mail string
	}
	var batch []row
	for rows.Next() {
		var x row
		if rows.Scan(&x.bid, &x.restaurant, &x.owner, &x.mail) == nil {
			batch = append(batch, x)
		}
	}
	rows.Close()
	n := 0
	for _, x := range batch {
		st := r.yesterdayStats(ctx, x.bid)
		// Only send if there was activity yesterday — a zero-order summary is noise.
		if st.orders == 0 {
			continue
		}
		data := transactional.DailySummaryData{
			Common:         transactional.Common{AssetBase: r.cfg.AssetBase, SiteURL: r.cfg.SiteURL, Name: firstWord(x.owner)},
			RestaurantName: x.restaurant, StatOrders: comma(st.orders), StatRevenue: "₦" + comma(st.revenueMinor/100),
			StatAvgPrep: st.avgPrep, SummaryDate: r.now().AddDate(0, 0, -1).Format("Monday, 2 January"),
			SummaryLine: st.summaryLine(), TopItems: r.topItems(ctx, x.bid), ReportsURL: r.cfg.Owner("/reports"),
		}
		if r.enqueue(ctx, &x.bid, "14-daily-summary", x.mail, fmt.Sprintf("14-daily-summary:%s:%s", x.bid, today), data, log) {
			n++
		}
	}
	return n
}

// aiSnapUpsell (13): free-plan owners (not trialing, not paid-active) who opted into product news and
// whose menu is empty (a proxy for "haven't used AI Snap"). Once per business.
func (r *Runner) aiSnapUpsell(ctx context.Context, log *slog.Logger) int {
	rows, err := r.pool.Query(ctx, `
		SELECT s.business_id, b.name, u.name, u.email
		FROM businesses b
		JOIN subscriptions s ON s.business_id = b.id
		JOIN users u ON u.business_id = b.id
		JOIN roles rr ON rr.id = u.role_id AND rr.kind = 'owner'
		LEFT JOIN business_settings st ON st.business_id = b.id
		WHERE u.status = 'active' AND u.email IS NOT NULL
		  AND s.status NOT IN ('active','pending_setup')
		  AND COALESCE((st.settings -> 'emails' ->> 'news')::boolean, false)
		  AND NOT EXISTS (SELECT 1 FROM items i WHERE i.business_id = b.id)`)
	if err != nil {
		log.Warn("scheduled: aisnap-upsell query failed", "err", err.Error())
		return 0
	}
	defer rows.Close()
	type row struct {
		bid                     uuid.UUID
		restaurant, owner, mail string
	}
	var batch []row
	for rows.Next() {
		var x row
		if rows.Scan(&x.bid, &x.restaurant, &x.owner, &x.mail) == nil {
			batch = append(batch, x)
		}
	}
	rows.Close()
	n := 0
	for _, x := range batch {
		data := transactional.AiSnapUpsellData{
			Common:         transactional.Common{AssetBase: r.cfg.AssetBase, SiteURL: r.cfg.SiteURL, Name: firstWord(x.owner)},
			RestaurantName: x.restaurant, BillingURL: r.cfg.Owner("/settings/billing"),
		}
		if r.enqueue(ctx, &x.bid, "13-aisnap-upsell", x.mail, fmt.Sprintf("13-aisnap-upsell:%s", x.bid), data, log) {
			n++
		}
	}
	return n
}

// trialEnding (04): trials whose trial_ends_at is ~3 days away.
func (r *Runner) trialEnding(ctx context.Context, log *slog.Logger) int {
	rows, err := r.pool.Query(ctx, `
		SELECT s.business_id, b.name, u.name, u.email, s.trial_ends_at
		FROM subscriptions s
		JOIN businesses b ON b.id = s.business_id
		JOIN users u ON u.business_id = s.business_id
		JOIN roles rr ON rr.id = u.role_id AND rr.kind = 'owner'
		WHERE s.status = 'pending_setup' AND u.status = 'active' AND u.email IS NOT NULL
		  AND s.trial_ends_at::date = (now() + interval '3 days')::date`)
	if err != nil {
		log.Warn("scheduled: trial-ending query failed", "err", err.Error())
		return 0
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var bid uuid.UUID
		var restaurant, owner, email string
		var ends time.Time
		if rows.Scan(&bid, &restaurant, &owner, &email, &ends) != nil {
			continue
		}
		st := r.stats(ctx, bid)
		data := transactional.TrialEndingData{
			Common:         transactional.Common{AssetBase: r.cfg.AssetBase, SiteURL: r.cfg.SiteURL, Name: firstWord(owner)},
			RestaurantName: restaurant, StatOrders: st.Orders, StatRevenue: st.Revenue, StatItems: st.Items,
			TrialEndDate: ends.Format("2 January"), BillingURL: r.cfg.Owner("/settings/billing"),
		}
		if r.enqueue(ctx, &bid, "04-trial-ending", email, fmt.Sprintf("04-trial-ending:%s:%s", bid, ends.Format("2006-01-02")), data, log) {
			n++
		}
	}
	return n
}

// trialLastDay (08): trials ending today.
func (r *Runner) trialLastDay(ctx context.Context, log *slog.Logger) int {
	rows, err := r.pool.Query(ctx, `
		SELECT s.business_id, b.name, u.name, u.email, s.trial_ends_at
		FROM subscriptions s
		JOIN businesses b ON b.id = s.business_id
		JOIN users u ON u.business_id = s.business_id
		JOIN roles rr ON rr.id = u.role_id AND rr.kind = 'owner'
		WHERE s.status = 'pending_setup' AND u.status = 'active' AND u.email IS NOT NULL
		  AND s.trial_ends_at::date = now()::date`)
	if err != nil {
		log.Warn("scheduled: trial-last-day query failed", "err", err.Error())
		return 0
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var bid uuid.UUID
		var restaurant, owner, email string
		var ends time.Time
		if rows.Scan(&bid, &restaurant, &owner, &email, &ends) != nil {
			continue
		}
		st := r.stats(ctx, bid)
		data := transactional.TrialLastDayData{
			Common:         transactional.Common{AssetBase: r.cfg.AssetBase, SiteURL: r.cfg.SiteURL, Name: firstWord(owner)},
			RestaurantName: restaurant, StatItems: st.Items, BillingURL: r.cfg.Owner("/settings/billing"),
		}
		if r.enqueue(ctx, &bid, "08-trial-last-day", email, fmt.Sprintf("08-trial-last-day:%s:%s", bid, ends.Format("2006-01-02")), data, log) {
			n++
		}
	}
	return n
}

// setupNudge (07): trialing businesses whose menu is still empty, 3 days after signup. Once per business.
func (r *Runner) setupNudge(ctx context.Context, log *slog.Logger) int {
	rows, err := r.pool.Query(ctx, `
		SELECT s.business_id, b.name, u.name, u.email, s.trial_ends_at
		FROM subscriptions s
		JOIN businesses b ON b.id = s.business_id
		JOIN users u ON u.business_id = s.business_id
		JOIN roles rr ON rr.id = u.role_id AND rr.kind = 'owner'
		WHERE s.status = 'pending_setup' AND u.status = 'active' AND u.email IS NOT NULL
		  AND b.created_at::date = (now() - interval '3 days')::date
		  AND NOT EXISTS (SELECT 1 FROM items i WHERE i.business_id = s.business_id)`)
	if err != nil {
		log.Warn("scheduled: setup-nudge query failed", "err", err.Error())
		return 0
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var bid uuid.UUID
		var restaurant, owner, email string
		var ends time.Time
		if rows.Scan(&bid, &restaurant, &owner, &email, &ends) != nil {
			continue
		}
		daysLeft := int(time.Until(ends).Hours() / 24)
		if daysLeft < 0 {
			daysLeft = 0
		}
		data := transactional.SetupNudgeData{
			Common:         transactional.Common{AssetBase: r.cfg.AssetBase, SiteURL: r.cfg.SiteURL, Name: firstWord(owner)},
			RestaurantName: restaurant, TrialDaysLeft: fmt.Sprintf("%d", daysLeft), MenuURL: r.cfg.Owner("/menu/add"),
		}
		if r.enqueue(ctx, &bid, "07-setup-nudge", email, fmt.Sprintf("07-setup-nudge:%s", bid), data, log) {
			n++
		}
	}
	return n
}

// RestaurantStats is the shared aggregate for 04/08/14 — order count, revenue + live menu-item count
// over the trial-to-date window. Formatted as display strings here (the UI/ledger own formatting).
type RestaurantStats struct {
	Orders  string
	Revenue string
	Items   string
}

func (r *Runner) stats(ctx context.Context, businessID uuid.UUID) RestaurantStats {
	var orders int64
	var revenueMinor int64
	_ = r.pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(total_minor), 0)
		FROM orders WHERE business_id = $1 AND status <> 'voided'`, businessID).Scan(&orders, &revenueMinor)
	var items int64
	_ = r.pool.QueryRow(ctx, `SELECT count(*) FROM items WHERE business_id = $1`, businessID).Scan(&items)
	return RestaurantStats{
		Orders:  comma(orders),
		Revenue: "₦" + comma(revenueMinor/100),
		Items:   comma(items),
	}
}

// dayStats is yesterday's aggregate for the daily summary.
type dayStats struct {
	orders       int64
	revenueMinor int64
	avgPrep      string
}

func (d dayStats) summaryLine() string {
	if d.orders == 0 {
		return "A quiet day — no orders yet."
	}
	return fmt.Sprintf("%s orders yesterday, %s taken. See the full breakdown in Reports.", comma(d.orders), "₦"+comma(d.revenueMinor/100))
}

// yesterdayStats aggregates orders + revenue for the previous calendar day (Lagos day boundary via the
// DB's now(); good enough for an 8am send). Avg prep is left "—" (not computed from timestamps yet).
func (r *Runner) yesterdayStats(ctx context.Context, businessID uuid.UUID) dayStats {
	var orders, revenue int64
	_ = r.pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(total_minor), 0)
		FROM orders
		WHERE business_id = $1 AND status <> 'voided'
		  AND created_at::date = (now() - interval '1 day')::date`, businessID).Scan(&orders, &revenue)
	return dayStats{orders: orders, revenueMinor: revenue, avgPrep: "—"}
}

// topItems returns yesterday's best-selling items (by qty) for the daily summary, up to 3.
func (r *Runner) topItems(ctx context.Context, businessID uuid.UUID) []transactional.RankedItem {
	rows, err := r.pool.Query(ctx, `
		SELECT ol.item_name_snapshot, sum(ol.qty) AS sold
		FROM order_lines ol
		JOIN orders o ON o.id = ol.order_id
		WHERE o.business_id = $1 AND o.status <> 'voided'
		  AND o.created_at::date = (now() - interval '1 day')::date
		GROUP BY ol.item_name_snapshot
		ORDER BY sold DESC
		LIMIT 3`, businessID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []transactional.RankedItem
	rank := 1
	for rows.Next() {
		var name string
		var sold int64
		if rows.Scan(&name, &sold) == nil {
			out = append(out, transactional.RankedItem{Rank: fmt.Sprintf("%d", rank), Name: name, Metric: comma(sold) + " sold"})
			rank++
		}
	}
	return out
}

func (r *Runner) enqueue(ctx context.Context, businessID *uuid.UUID, kind, to, dedupe string, data any, log *slog.Logger) bool {
	env, err := transactional.Build(kind, to, dedupe, data)
	if err != nil {
		log.Warn("scheduled: build failed", "kind", kind, "err", err.Error())
		return false
	}
	if err := transactional.Enqueue(ctx, r.pool, businessID, env); err != nil {
		log.Warn("scheduled: enqueue failed", "kind", kind, "err", err.Error())
		return false
	}
	return true
}

func firstWord(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			return s[:i]
		}
	}
	return s
}

func comma(n int64) string {
	s := fmt.Sprintf("%d", n)
	if n < 0 {
		return s
	}
	var out []byte
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	return string(out)
}
