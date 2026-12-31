# Transactional email templates (sprint 019 F4)

**Status: HTML templates only — NOT wired to any send path.** These are the ready-to-wire deliverable from
sprint 019 F4. The event hooks (who sends what, when) are a later cycle. Per Feranmi's decision: translate the
17 designs to HTML, redesign the pre-existing mails onto the same shell, include password-reset but leave it
unused.

## Why a subdirectory
`mail.go` parses the live template set with `ParseFS(files, "templates/*.html")` — a **top-level** glob. These
templates live in `templates/transactional/` so they are embedded (via `//go:embed templates`) and bundled, but
**not** parsed into the live set, so adding them can never break the running mailer or collide with the booking
templates. Wiring later means: move/parse the chosen ones and call them from the relevant event.

## The shared visual system (matches the Figma kit `6125:21943` / `6125:22683`)
Every template is a full, self-contained HTML document in the house style already used by
`../customer-email.html`:
- **Table-based, inline-styled, light-mode only** (`color-scheme: light only`); web-safe Geist stack with
  fallbacks; max-width 600; single-column reflow under 620px via the `@media` block.
- **Shell:** white rounded card on `#f5f5f4`; header with the Servd mark (`{{.AssetBase}}/servd-logo.png`); a
  hero band; body; a "Served with care, the Servd team" sign-off; a footer. Brand `#1e3a8a`, ink `#1f1d1a`,
  muted `#5e5c57`, hairline `#e1e0dc`, tint `#eef2fc`.
- **Reusable blocks** (inlined per template, mirroring the Figma components): Button (pill, brand bg),
  Pill (status chip), Detail row (label ⋯ value), Stat, Step row (icon + title + body), Check row, Bullet row,
  Line item (receipts), Amount block (big ₦ + sub-line).
- **Placeholders** are Go `html/template` fields (`{{.RestaurantName}}`, `{{.Code}}`, `{{.Amount}}`, …) so wiring
  later just fills a struct per template.

## The 17 (+ re-skins)
| # | File | Event (to wire later) |
|---|---|---|
| 01 | `01-verify-email.html` | OTP code (redesign of the existing plain OTP mail) ✅ built |
| 02 | `02-welcome.html` | business signed up / trial started ✅ built |
| 03 | `03-staff-invite.html` | POST /owner/staff ✅ built |
| 04 | `04-trial-ending.html` | trial-ending cron |
| 05 | `05-password-reset.html` | **HTML only, left unused** (gated on #13) ✅ built, unreferenced |
| 06 | `06-new-sign-in.html` | new sign-in alert |
| 07 | `07-setup-nudge.html` | no menu yet |
| 08 | `08-trial-last-day.html` | trial last day cron |
| 09 | `09-subscription-started.html` | subscription started |
| 10 | `10-payment-receipt.html` | payment captured ✅ built |
| 11 | `11-payment-failed.html` | payment failed |
| 12 | `12-subscription-cancelled.html` | subscription cancelled |
| 13 | `13-aisnap-upsell.html` | AI-Snap upsell |
| 14 | `14-daily-summary.html` | daily-summary cron |
| 15 | `15-aisnap-ready.html` | AI-Snap job done |
| 16 | `16-payout-account-changed.html` | payout account changed ✅ built |
| 17 | `17-guest-receipt.html` | guest order settled ✅ built |
| — | re-skin: booking customer/team | demo booking (already live; restyle onto this shell) |
| — | re-skin: support ack/reply | support thread (currently plain-text) |

**All 17 are now built as .html files** (verified: every one parses as a valid html/template and renders with
sample data without error — see `TestTransactionalTemplatesParse`). They share one shell + the block set
(hero/steps, detail rows, line items, amount, stats, bullets, check rows, code block, CTA). Still **not wired**
to any send path (per decision) — they are ready-to-wire files. A `.txt` twin per template is the only piece
left for when they are wired.

## A `.txt` counterpart
The live mailer pairs `.html` + `.txt`. When these are wired, add a plain-text twin per template (as the booking
templates have). Not built here (no wiring this cycle), noted so it isn't forgotten.
