// Package lifecycleemails turns lifecycle outbox events (subscription, identity, payout, AI-Snap) into designed transactional emails (sprint 019 F4). Originally subscription lifecycle outbox events into designed transactional emails
// (sprint 019 F4): a successful renewal → payment receipt (10), a failed charge → payment failed (11),
// a cancellation → subscription cancelled (12), a first subscription → subscription started (09). It
// wraps the worker's outbox dispatcher the same way payoutalerts does: forward every event to the next
// dispatcher first (so SSE is never delayed by email), then, for billing events, enqueue a transactional
// email. Enqueuing (not sending) routes through the idempotent email.send dispatcher + sent-log.
package lifecycleemails

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/outbox"
	"servd/backend/internal/platform/transactional"

	"github.com/google/uuid"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Kinds (duplicated as string literals — platform must not import modules). Mirror
// subscription.Event* exactly.
const (
	kindInvoicePaid     = "subscription.invoice.paid"
	kindInvoiceFailed   = "subscription.invoice.failed"
	kindSubCancelled    = "subscription.subscription.cancelled"
	kindBusinessCreated = "identity.business.created" // signup → 18 account-created
	kindNewSignIn       = "identity.new_sign_in"      // owner sign-in → 06 new sign-in
	kindPayoutChanged   = "payout.account_changed"    // default payout account → 16
	kindAiSnapExtracted = "aisnap.job.extracted"      // AI-Snap finished → 15 menu ready to review
	kindStaffCreated    = "identity.staff.created"    // staff invited → 03 staff invite
	kindOrderPaid       = "payment.order.paid"        // guest paid → 17 guest receipt (if email given)
)

// rolePermissions maps a role name to the "As <role> you can" bullets shown in the invite card (03).
// Falls back to a generic set for an unknown/custom role.
func rolePermissions(role string) []string {
	switch role {
	case "Kitchen":
		return []string{"See new orders the moment they come in", "Move orders from preparing to ready", "Mark menu items as sold out"}
	case "Waiter":
		return []string{"Take orders at the table", "Call the kitchen for a table", "Mark a table as paid"}
	case "Manager":
		return []string{"See every order and sale", "Manage the menu and tables", "Invite and manage staff"}
	default:
		return []string{"Sign in to " + role + " on Servd", "See what your role covers", "Get started in minutes"}
	}
}

// Dispatcher implements outbox.Dispatcher.
type Dispatcher struct {
	pool *pgxpool.Pool
	next outbox.Dispatcher
	cfg  transactional.Config
	log  *slog.Logger
}

// New wraps next with billing emails.
func New(pool *pgxpool.Pool, next outbox.Dispatcher, cfg transactional.Config, log *slog.Logger) *Dispatcher {
	return &Dispatcher{pool: pool, next: next, cfg: cfg, log: log}
}

type invoicePayload struct {
	InvoiceID      string `json:"invoiceId"`
	SubscriptionID string `json:"subscriptionId"`
	Status         string `json:"status"`
	AmountMinor    int64  `json:"amountMinor"`
	Currency       string `json:"currency"`
}

type subPayload struct {
	SubscriptionID   string `json:"subscriptionId"`
	Status           string `json:"status"`
	PlanCode         string `json:"planCode,omitempty"`
	CurrentPeriodEnd string `json:"currentPeriodEnd,omitempty"`
}

// Dispatch forwards to next, then (best-effort) enqueues the matching billing email.
func (d *Dispatcher) Dispatch(ctx context.Context, e outbox.Event) error {
	if err := d.next.Dispatch(ctx, e); err != nil {
		return err
	}
	log := logging.FromContext(ctx, d.log)

	// Signup: the event payload carries owner name/email + business name, so no DB lookup is needed.
	if e.Kind == kindBusinessCreated {
		var p struct {
			BusinessID   string `json:"businessId"`
			BusinessName string `json:"businessName"`
			OwnerName    string `json:"ownerName"`
			OwnerEmail   string `json:"ownerEmail"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil || p.OwnerEmail == "" {
			return nil
		}
		common := transactional.Common{AssetBase: d.cfg.AssetBase, SiteURL: d.cfg.SiteURL, Name: firstWord(p.OwnerName)}
		// 18 account-created: the signup acknowledgement.
		if env, err := transactional.Build("18-account-created", p.OwnerEmail, "18-account-created:"+p.BusinessID, transactional.AccountCreatedData{
			Common: common, RestaurantName: p.BusinessName, DashboardURL: d.cfg.Owner("/dashboard"),
		}); err == nil {
			if err := transactional.Enqueue(ctx, d.pool, e.BusinessID, env); err != nil {
				log.Warn("account-created email: enqueue failed", "err", err.Error())
			}
		} else {
			log.Warn("account-created email: build failed", "err", err.Error())
		}
		// 02 welcome / trial-started: the trial auto-starts at signup, so fire it here with the computed
		// trial end (signup + 14 days). The dedupe_key keeps it to one send per business.
		trialEnd := e.CreatedAt.AddDate(0, 0, 14).Format("2 January")
		if env, err := transactional.Build("02-welcome", p.OwnerEmail, "02-welcome:"+p.BusinessID, transactional.WelcomeData{
			Common: common, RestaurantName: p.BusinessName, TrialEndDate: trialEnd, MenuURL: d.cfg.Owner("/menu/add"),
		}); err == nil {
			if err := transactional.Enqueue(ctx, d.pool, e.BusinessID, env); err != nil {
				log.Warn("welcome email: enqueue failed", "err", err.Error())
			}
		} else {
			log.Warn("welcome email: build failed", "err", err.Error())
		}
		return nil
	}

	// New sign-in security email (06): payload carries everything; dedupe per (business + device).
	if e.Kind == kindNewSignIn {
		var p struct {
			BusinessID string `json:"businessId"`
			UserEmail  string `json:"userEmail"`
			UserName   string `json:"userName"`
			Device     string `json:"device"`
			Location   string `json:"location"`
			SignInTime string `json:"signInTime"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil || p.UserEmail == "" {
			return nil
		}
		restaurant := "your restaurant"
		if e.BusinessID != nil {
			restaurant = d.businessName(ctx, *e.BusinessID)
		}
		dedupe := "06-new-sign-in:" + p.BusinessID + ":" + p.Device
		env, err := transactional.Build("06-new-sign-in", p.UserEmail, dedupe, transactional.NewSignInData{
			Common:         transactional.Common{AssetBase: d.cfg.AssetBase, SiteURL: d.cfg.SiteURL, Name: firstWord(p.UserName)},
			RestaurantName: restaurant,
			Device:         fallback(p.Device, "a device"),
			Location:       fallback(p.Location, "an unknown location"),
			SignInTime:     fallback(p.SignInTime, "just now"),
			SecurityURL:    d.cfg.Owner("/settings/security"),
		})
		if err == nil {
			if err := transactional.Enqueue(ctx, d.pool, e.BusinessID, env); err != nil {
				log.Warn("new-sign-in email: enqueue failed", "err", err.Error())
			}
		}
		return nil
	}

	// Payout account changed security email (16): needs the owner email; payload carries prev→new.
	if e.Kind == kindPayoutChanged {
		if e.BusinessID == nil {
			return nil
		}
		var p struct {
			BusinessID      string `json:"businessId"`
			PreviousAccount string `json:"previousAccount"`
			NewAccount      string `json:"newAccount"`
			AccountName     string `json:"accountName"`
			ChangedAt       string `json:"changedAt"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil
		}
		name, email, restaurant, ok := d.owner(ctx, *e.BusinessID)
		if !ok || email == "" {
			return nil
		}
		changedBy := name
		if changedBy == "" {
			changedBy = "an owner"
		}
		env, err := transactional.Build("16-payout-account-changed", email, "16-payout-account-changed:"+p.BusinessID+":"+p.NewAccount, transactional.PayoutAccountChangedData{
			Common:          transactional.Common{AssetBase: d.cfg.AssetBase, SiteURL: d.cfg.SiteURL, Name: name},
			RestaurantName:  restaurant,
			PreviousAccount: fallback(p.PreviousAccount, "no previous account"),
			NewAccount:      p.NewAccount,
			ChangedBy:       changedBy,
			ChangedAt:       fallback(p.ChangedAt, "just now"),
			SecurityURL:     d.cfg.Owner("/settings/payouts"),
		})
		if err == nil {
			if err := transactional.Enqueue(ctx, d.pool, e.BusinessID, env); err != nil {
				log.Warn("payout-changed email: enqueue failed", "err", err.Error())
			}
		}
		return nil
	}

	// Guest receipt email (17): a guest paid. Sent only when they gave an email at checkout. Queries
	// the order + its lines; restaurant-branded (not Servd).
	if e.Kind == kindOrderPaid {
		var p struct {
			OrderID string `json:"orderId"`
			Method  string `json:"method"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil || p.OrderID == "" {
			return nil
		}
		d.guestReceipt(ctx, p.OrderID, p.Method, log)
		return nil
	}

	// Staff invite email (03): a staff member was added. AcceptURL points at the accounts login with
	// their email — staff sign in by OTP, so "accept" = first login (no bespoke token flow needed).
	if e.Kind == kindStaffCreated {
		if e.BusinessID == nil {
			return nil
		}
		var p struct {
			BusinessID string `json:"businessId"`
			UserID     string `json:"userId"`
			Name       string `json:"name"`
			Email      string `json:"email"`
			RoleName   string `json:"roleName"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil || p.Email == "" {
			return nil
		}
		ownerName, _, restaurant, _ := d.owner(ctx, *e.BusinessID)
		if ownerName == "" {
			ownerName = "Your team"
		}
		env, err := transactional.Build("03-staff-invite", p.Email, "03-staff-invite:"+p.UserID, transactional.StaffInviteData{
			Common:             transactional.Common{AssetBase: d.cfg.AssetBase, SiteURL: d.cfg.SiteURL, Name: firstWord(p.Name)},
			RestaurantName:     restaurant,
			RestaurantInitials: initials(restaurant),
			InvitedBy:          ownerName,
			Role:               p.RoleName,
			Permissions:        rolePermissions(p.RoleName),
			Email:              p.Email,
			AcceptURL:          d.cfg.Accounts("/login"),
		})
		if err == nil {
			if err := transactional.Enqueue(ctx, d.pool, e.BusinessID, env); err != nil {
				log.Warn("staff-invite email: enqueue failed", "err", err.Error())
			}
		}
		return nil
	}

	// AI-Snap ready email (15): the owner's menu was extracted and is ready to review.
	if e.Kind == kindAiSnapExtracted {
		if e.BusinessID == nil {
			return nil
		}
		var p struct {
			JobID     string `json:"jobId"`
			ItemCount int    `json:"itemCount"`
			DishCount int    `json:"dishCount"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return nil
		}
		name, email, _, ok := d.owner(ctx, *e.BusinessID)
		if !ok || email == "" {
			return nil
		}
		itemStr := itoa(p.ItemCount)
		env, err := transactional.Build("15-aisnap-ready", email, "15-aisnap-ready:"+p.JobID, transactional.AiSnapReadyData{
			Common:        transactional.Common{AssetBase: d.cfg.AssetBase, SiteURL: d.cfg.SiteURL, Name: name},
			PhotoCount:    "your",  // the event doesn't carry a photo count; the body reads naturally
			ItemCount:     itemStr, // the one that matters
			CategoryCount: "—",     // not on the event; graceful dash
			SizedCount:    "—",
			AddonCount:    "—",
			MenuURL:       d.cfg.Owner("/menu/ai-snap/review"),
		})
		if err == nil {
			if err := transactional.Enqueue(ctx, d.pool, e.BusinessID, env); err != nil {
				log.Warn("aisnap-ready email: enqueue failed", "err", err.Error())
			}
		}
		return nil
	}

	switch e.Kind {
	case kindInvoicePaid, kindInvoiceFailed, kindSubCancelled:
	default:
		return nil
	}
	if e.BusinessID == nil {
		return nil
	}

	name, email, restaurant, ok := d.owner(ctx, *e.BusinessID)
	if !ok || email == "" {
		return nil // no owner email on file — nothing to send
	}
	common := transactional.Common{AssetBase: d.cfg.AssetBase, SiteURL: d.cfg.SiteURL, Name: name}
	billingURL := d.cfg.Owner("/settings/billing")
	dashURL := d.cfg.Owner("/dashboard")

	var env transactional.Envelope
	var err error
	switch e.Kind {
	case kindInvoicePaid:
		// 09 "You're all set" — once per subscription (the dedupe_key gates it so a renewal invoice.paid
		// doesn't re-send). 10 payment-receipt — once per invoice (every successful charge), enqueued
		// separately with its own dedupe key so both land. 10 carries the VAT split + a link to the
		// branded invoice PDF (owner app → billing → invoices/:id).
		var p invoicePayload
		_ = json.Unmarshal(e.Payload, &p)
		d.paymentReceipt(ctx, p, common, email, restaurant, log)
		env, err = transactional.Build("09-subscription-started", email, "09-subscription-started:"+p.SubscriptionID, transactional.SubscriptionStartedData{
			Common: common, RestaurantName: restaurant, PlanName: "your plan", Amount: ngn(p.AmountMinor), RenewalDate: "your next billing date", DashboardURL: dashURL,
		})
	case kindInvoiceFailed:
		var p invoicePayload
		_ = json.Unmarshal(e.Payload, &p)
		env, err = transactional.Build("11-payment-failed", email, "11-payment-failed:"+p.InvoiceID, transactional.PaymentFailedData{
			Common: common, RestaurantName: restaurant, PlanName: "your plan", Amount: ngn(p.AmountMinor), FailReason: "the payment was declined", RetryDate: "in a few days", DowngradeDate: "soon", BillingURL: billingURL,
		})
	case kindSubCancelled:
		var p subPayload
		_ = json.Unmarshal(e.Payload, &p)
		env, err = transactional.Build("12-subscription-cancelled", email, "12-subscription-cancelled:"+p.SubscriptionID, transactional.SubscriptionCancelledData{
			Common: common, RestaurantName: restaurant, AccessUntil: humanDate(p.CurrentPeriodEnd), BillingURL: billingURL,
		})
	}
	if err != nil {
		log.Warn("billing email: build failed", "kind", e.Kind, "err", err.Error())
		return nil
	}
	if err := transactional.Enqueue(ctx, d.pool, e.BusinessID, env); err != nil {
		log.Warn("billing email: enqueue failed", "kind", e.Kind, "err", err.Error())
		return nil
	}
	log.Info("billing email enqueued", "kind", e.Kind)
	return nil
}

// owner resolves the active owner's name, email + the restaurant name for a business.
func (d *Dispatcher) owner(ctx context.Context, businessID uuid.UUID) (name, email, restaurant string, ok bool) {
	row := d.pool.QueryRow(ctx, `
		SELECT u.name, u.email, b.name
		FROM users u
		JOIN roles r ON r.id = u.role_id AND r.kind = 'owner'
		JOIN businesses b ON b.id = u.business_id
		WHERE u.business_id = $1 AND u.status = 'active' AND u.email IS NOT NULL
		ORDER BY u.created_at ASC
		LIMIT 1`, businessID)
	var em *string
	if err := row.Scan(&name, &em, &restaurant); err != nil {
		return "", "", "", false
	}
	if em != nil {
		email = *em
	}
	return firstWord(name), email, restaurant, true
}

// paymentReceipt enqueues email 10 (payment receipt) for a paid subscription invoice — once per
// invoice. It loads the invoice (plan/period/amount) + the subscription's payment provider, splits
// the VAT-inclusive total at 7.5%, and links to the branded invoice PDF on the owner app. Best-effort:
// any query/build error logs and sends nothing (09 still goes out on the main path).
func (d *Dispatcher) paymentReceipt(ctx context.Context, p invoicePayload, common transactional.Common, email, restaurant string, log *slog.Logger) {
	if p.InvoiceID == "" || email == "" {
		return
	}
	var (
		amountMinor               int64
		currency, provider        string
		planName, cycle           *string
		periodStart, periodEnd, createdAt time.Time
	)
	err := d.pool.QueryRow(ctx, `
		SELECT i.amount_minor, i.currency, i.plan_name, i.cycle, i.period_start, i.period_end, i.created_at,
		       s.provider
		FROM invoices i
		JOIN subscriptions s ON s.id = i.subscription_id
		WHERE i.id = $1`, p.InvoiceID).
		Scan(&amountMinor, &currency, &planName, &cycle, &periodStart, &periodEnd, &createdAt, &provider)
	if err != nil {
		log.Warn("payment-receipt email: load invoice failed", "err", err.Error())
		return
	}

	// VAT split: prices are quoted VAT-inclusive (7.5%). vat = round(total*rate/(10000+rate)).
	const vatBips = 750
	vat := (amountMinor*vatBips + (10000+vatBips)/2) / (10000 + vatBips)
	subtotal := amountMinor - vat

	plan := "Subscription"
	if planName != nil && *planName != "" {
		plan = *planName
	}
	if cycle != nil && *cycle != "" {
		plan += " — " + strings.Title(*cycle) //nolint:staticcheck // ASCII cycle codes, display-only
	}
	method := "Card"
	switch provider {
	case "payshiga", "paystack", "bachs":
		method = "Card"
	case "", "mock":
		method = "Card on file"
	}

	data := transactional.PaymentReceiptData{
		Common:         common,
		RestaurantName: restaurant,
		PlanName:       plan,
		Amount:         ngn(amountMinor),
		PeriodLabel:    periodStart.UTC().Format("2 Jan") + " – " + periodEnd.UTC().Format("2 Jan 2006"),
		Subtotal:       ngn(subtotal),
		Vat:            ngn(vat),
		VatRate:        "7.5%",
		Method:         method,
		PaidDate:       createdAt.UTC().Format("2 January 2006"),
		Reference:      "SRV-" + strings.ToUpper(firstHex(p.InvoiceID)),
		RenewalDate:    periodEnd.UTC().Format("2 January"),
		// Branded invoice PDF lives behind the owner-app billing screen, which calls
		// GET /owner/billing/invoices/:id/pdf and opens the presigned download.
		InvoiceURL: d.cfg.Owner("/settings/billing/invoices/" + p.InvoiceID),
	}
	env, berr := transactional.Build("10-payment-receipt", email, "10-payment-receipt:"+p.InvoiceID, data)
	if berr != nil {
		log.Warn("payment-receipt email: build failed", "err", berr.Error())
		return
	}
	if err := transactional.Enqueue(ctx, d.pool, nil, env); err != nil {
		log.Warn("payment-receipt email: enqueue failed", "err", err.Error())
		return
	}
	log.Info("payment-receipt email enqueued", "invoice", p.InvoiceID)
}

// firstHex returns the first hyphen-delimited segment of a UUID string (the readable invoice suffix).
func firstHex(id string) string {
	if i := strings.IndexByte(id, '-'); i > 0 {
		return id[:i]
	}
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// guestReceipt loads the order (+ guest email, totals, table) and its lines, and sends email 17 when
// the guest left an email. Best-effort; a missing email or any query error simply sends nothing.
func (d *Dispatcher) guestReceipt(ctx context.Context, orderID, method string, log *slog.Logger) {
	var (
		ref, restaurant, inits string
		guestEmail, tableName  *string
		subtotal, vat, total   int64
		paidAt                 time.Time
	)
	err := d.pool.QueryRow(ctx, `
		SELECT o.ref, b.name, o.guest_email, t.label,
		       o.subtotal_minor, o.tax_total_minor, o.total_minor, COALESCE(o.updated_at, o.created_at)
		FROM orders o
		JOIN businesses b ON b.id = o.business_id
		LEFT JOIN tables t ON t.id = o.table_id
		WHERE o.id = $1`, orderID).Scan(&ref, &restaurant, &guestEmail, &tableName, &subtotal, &vat, &total, &paidAt)
	if err != nil || guestEmail == nil || *guestEmail == "" {
		return
	}
	inits = initials(restaurant)
	table := "Your table"
	if tableName != nil && *tableName != "" {
		table = *tableName
	}
	// Line items
	var items []transactional.LineItem
	rows, lerr := d.pool.Query(ctx, `
		SELECT qty, item_name_snapshot, COALESCE(variation_label_snapshot, ''), line_total_minor
		FROM order_lines WHERE order_id = $1 ORDER BY created_at`, orderID)
	if lerr == nil {
		defer rows.Close()
		for rows.Next() {
			var qty int
			var name, modifier string
			var lineTotal int64
			if rows.Scan(&qty, &name, &modifier, &lineTotal) == nil {
				items = append(items, transactional.LineItem{Qty: itoa(qty), Name: name, Modifier: modifier, LineTotal: "₦" + comma(lineTotal/100)})
			}
		}
	}
	vatRate := "7.5%"
	data := transactional.GuestReceiptData{
		Common:         transactional.Common{AssetBase: d.cfg.AssetBase, SiteURL: d.cfg.SiteURL},
		RestaurantName: restaurant, RestaurantInitials: inits, TableLabel: table, OrderRef: ref,
		Total: "₦" + comma(total/100), PaymentMethod: methodLabel(method), PaidAt: paidAt.Format("2 Jan, 3:04pm"),
		Items: items, Subtotal: "₦" + comma(subtotal/100), Vat: "₦" + comma(vat/100), VatRate: vatRate,
	}
	env, berr := transactional.Build("17-guest-receipt", *guestEmail, "17-guest-receipt:"+orderID, data)
	if berr != nil {
		log.Warn("guest-receipt email: build failed", "err", berr.Error())
		return
	}
	if err := transactional.Enqueue(ctx, d.pool, nil, env); err != nil {
		log.Warn("guest-receipt email: enqueue failed", "err", err.Error())
	}
}

func methodLabel(m string) string {
	switch m {
	case "transfer", "bank_transfer":
		return "bank transfer"
	case "card":
		return "card"
	case "cash":
		return "cash"
	case "":
		return "payment"
	default:
		return m
	}
}

// businessName looks up a restaurant name by id (falls back on miss — the email degrades gracefully).
func (d *Dispatcher) businessName(ctx context.Context, id uuid.UUID) string {
	var name string
	if err := d.pool.QueryRow(ctx, `SELECT name FROM businesses WHERE id = $1`, id).Scan(&name); err != nil || name == "" {
		return "your restaurant"
	}
	return name
}

func itoa(n int) string { return fmt.Sprintf("%d", n) }

// initials returns up to two uppercase initials from a name ("Ofada House" → "OH").
func initials(name string) string {
	var out []rune
	prevSpace := true
	for _, r := range name {
		if r == ' ' {
			prevSpace = true
			continue
		}
		if prevSpace {
			if r >= 'a' && r <= 'z' {
				r = r - 'a' + 'A'
			}
			out = append(out, r)
			if len(out) == 2 {
				break
			}
		}
		prevSpace = false
	}
	if len(out) == 0 {
		return "•"
	}
	return string(out)
}

func fallback(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func firstWord(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			return s[:i]
		}
	}
	return s
}

func ngn(minor int64) string { return fmt.Sprintf("₦%s", comma(minor/100)) }

func comma(n int64) string {
	s := fmt.Sprintf("%d", n)
	if n < 0 {
		return s
	}
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
}

// humanDate turns an ISO date into a friendly one; passthrough if it's already short or empty.
func humanDate(iso string) string {
	if len(iso) >= 10 {
		return iso[:10]
	}
	if iso == "" {
		return "the end of your billing period"
	}
	return iso
}
