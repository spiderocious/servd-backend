//go:build integration

package payment

import (
	"context"
	"testing"

	"servd/backend/internal/platform/testinfra"

	"github.com/google/uuid"
)

// A refund that needs approval is requested by one person and approved by another; the requester can never
// approve their own, a request is decided once, and another restaurant cannot see or decide it.
func TestIntegration_RefundApproval_RequestThenApprove_NeverTheRequester(t *testing.T) {
	h := testinfra.New(t)
	s := seed(t, h)
	svc := liveService(h)
	ctx := context.Background()
	rr := newRefundRequests(h.Pool, svc, func(context.Context, uuid.UUID) bool { return true })

	cash := svc.RecordCash(ctx, s.biz, RecordCashReq{OrderID: s.order.String()})
	if !cash.IsOk() {
		t.Fatalf("cash: %s", cash.Failure().Code.Identity)
	}
	payID := cash.Value().ID
	if !rr.required(ctx, s.biz) {
		t.Fatal("policy says approval is required")
	}
	requester, approver := uuid.New(), uuid.New()

	req := rr.create(ctx, s.biz, requester, RefundReq{PaymentID: payID})
	if !req.IsOk() || req.Value().Status != "pending" {
		t.Fatalf("request refund: %+v", req)
	}
	rid := uuid.MustParse(req.Value().ID)

	if self := rr.decide(ctx, s.biz, rid, requester, true); self.IsOk() || self.Failure().Code.Identity != CodeRefundSelfApprove.Identity {
		t.Fatalf("the requester must not approve their own request, got %+v", self)
	}
	// another restaurant cannot decide it
	if other := rr.decide(ctx, uuid.New(), rid, approver, true); other.IsOk() {
		t.Fatalf("a different restaurant must not be able to decide this request")
	}
	ok := rr.decide(ctx, s.biz, rid, approver, true)
	if !ok.IsOk() || ok.Value().Status != "approved" {
		t.Fatalf("a different person approves: %+v", ok)
	}
	var pstate string
	h.Pool.QueryRow(ctx, `SELECT payment_state FROM orders WHERE id=$1`, s.order).Scan(&pstate)
	if pstate != "refunded" {
		t.Fatalf("approving should run the refund, order payment_state=%s", pstate)
	}
	if again := rr.decide(ctx, s.biz, rid, approver, true); again.IsOk() {
		t.Fatalf("a request is decided once")
	}
}
