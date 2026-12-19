# Design note — staff order placement ("waiter takes an order on behalf of a table")

**Status:** ✅ BUILT 2026-12-18 (plan approved). All three open questions resolved as the
recommended answers: Q1 auto-open session = yes; Q2 pay-after only; Q3 new order on the same session
(not mutate). Endpoint `POST /staff/branches/:branchId/orders` (gate take-orders), code
`SV-ORD-OK-0055` (`order.staff_placed`), tenant-guarded via a `TableResolver` seam
(table→branch, order never imports table). Unit + integration green.
The original design below is kept for the record.

---

**Status (original):** DESIGN ONLY — not built. Awaiting sign-off on the shape below.
**Date:** 2026-12-18 · **Why:** `product-gap.md` "Add to order" / `waiter-calls-screen.tsx` inert button.
**Decision taken:** build a real staff order-placement endpoint (not leave it inert).

---

## The gap

Today only a **guest** can create an order: `POST /orders/:tableToken` → `PlaceOrder`. A waiter
standing at a table with the guest's phone-less order cannot enter it into Servd — the "Add to
order" tap in `waiter-calls-screen.tsx` has no backend to call. Staff order routes are all read
(`getOrder`, `listOrders`) or lifecycle (`serve`, `void`, `bump-prep`); none create an order.

## What already exists and is reusable

`PlaceOrder` ([order.service.go:73](./order.service.go)) is driven entirely by a resolved
**scope** `{BusinessID, BranchID, TableID}` plus the line list. Everything after scope resolution —
server-side pricing against the live menu, sold-out/off-menu rejection, tax freeze, the one-tx
insert of order + snapshotted lines + kitchen ticket + per-line tick rows + `order.created` SSE,
session attachment for batch-settle — is **scope-agnostic** and should be shared verbatim.

So the only real new work is **a second way to obtain scope**: not from a guest table-token, but
from an authenticated staffer naming a table (or an open session) in their own business.

## Proposed endpoint

```
POST /staff/branches/:branchId/orders      gate: take-orders (waiters, managers, kitchen)
```

Body (mirrors the guest `PlaceOrderReq` plus the table it's for):
```jsonc
{
  "tableId": "<uuid>",          // required: which table this order is for
  "lines": [                    // same line shape as the guest order
    { "itemId": "<uuid>", "variationId": "<uuid?>", "sideIds": ["<uuid>"], "qty": 2, "note": "no onions" }
  ],
  "note": "allergy: nuts"       // optional order note
}
```
- **Scope resolution (the new part):** `businessID` comes from the authenticated principal (never
  the body — tenant scoping rule); `branchID` from the path; `tableId` validated to belong to that
  business+branch. No token involved. Cross-tenant table id → `CodeTableNotFound` (404-style for a
  table that isn't theirs is fine here — it's not cross-*tenant* data exposure, it's a bad id in
  your own business; but keep the existing 403-not-404 posture for a table in *another* business).
- **Reuse:** extract the current `PlaceOrder` body into an internal
  `placeInScope(ctx, scope GuestScope, req PlaceOrderReq)` and have BOTH the guest path and the new
  staff path call it. `PlaceOrder` becomes: resolve token → `placeInScope`. The staff path becomes:
  resolve principal + path + tableId → `placeInScope`. **Zero duplication of pricing/tax/ticket.**
- **Session attach:** same as guest — if the table has an open session, the order joins it (so a
  waiter-entered order batch-settles with the rest of the table's bill). If there's no open
  session, consider auto-opening one (a waiter entering an order implies the table is occupied) —
  **open question below.**

## Open questions for sign-off

1. **Auto-open a session?** When a waiter places an order for a table with no open session, do we
   (a) auto-open one (treat "took an order" as "seated"), or (b) require the table be opened first
   (the walk-in/seat action we just wired)? Recommend **(a)** — it matches how a waiter actually
   works and avoids a two-step dance; the open occupancy then shows on the floor immediately.
2. **Pay-before vs pay-after for staff orders?** The guest path is pay-after (dine-in default).
   Staff-entered orders are inherently dine-in/pay-after (the waiter is at the table). Recommend
   **pay-after only** for v1; a staff-initiated charge is already covered by `InitiateCharge`.
3. **"Add to" an existing order vs new order?** The FE label says "Add to order." Does the waiter
   add lines to the table's *existing* open order, or create a *new* order on the same session?
   Servd's model is **immutable orders** (lines are snapshotted at placement; a ticket is created
   per order). Adding lines to a cooked/served order breaks the ticket model. Recommend **new order
   on the same session** — the floor/bill already aggregates a session's orders, so "add to order"
   from the guest's view = "another order on this table," which settles together. This keeps the
   immutability + one-ticket-per-order invariants intact. **This is the most important one to
   confirm** — it decides whether this is a small addition (new order, reuse everything) or a
   larger change (mutable orders + ticket amendment, which I'd push back on).

## New codes (if built)

- `SV-ORD-OK-00NN` `order.staff_placed` (201) — staff order created. (Or reuse the guest
  placement success code; lean toward a distinct one so the audit trail shows staff-entered.)
- Reuse all existing line/pricing failure codes (`CodeItemUnavailable`, `CodeVariationBad`,
  `CodeSideBad`, `CodeItemNotOnMenu`, `CodeBadQty`, `CodeEmptyOrder`) unchanged.
- `CodeTableNotFound` for a bad/foreign table id.

## Test plan (if built)

- staff places a valid order for their table → 201, order on the table's session, ticket created,
  `order.created` emitted (same assertions as the guest path).
- sold-out / off-menu / bad-qty line → same failure codes as guest (proves the shared path).
- table id from another business → rejected (tenant scoping).
- auto-open session (if Q1=a) → a floor read now shows the table occupied.
- integration: the shared `placeInScope` extraction doesn't change any guest-path behavior
  (existing guest tests stay green).

## Effort

Small-to-medium **iff** Q3 = "new order on the same session" (the recommended answer): it's a
refactor-to-share + a thin new scope resolver + one route/handler/code + tests. If Q3 = "mutate an
existing order," it's a much larger, invariant-touching change and I'd want a separate discussion.
