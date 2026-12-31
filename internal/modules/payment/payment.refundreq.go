package payment

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"
)

// Refund approval (sprint 022 D22-22). When a restaurant has the "refund approvals" plan feature AND has
// turned on manager approval, a refund is REQUESTED first and APPROVED by a different person.
var (
	CodeRefundRequested   = codes.New("SV-PAY-OK-0020", "payment.refund_requested", codes.SevOK, http.StatusAccepted)
	CodeRefundRequestList = codes.New("SV-PAY-OK-0021", "payment.refund_request_list", codes.SevOK, http.StatusOK)
	CodeRefundDecided     = codes.New("SV-PAY-OK-0022", "payment.refund_decided", codes.SevOK, http.StatusOK)
	CodeRefundSelfApprove = codes.New("SV-PAY-ERR-0050", "payment.refund_self_approve", codes.SevForbidden, http.StatusForbidden)
	CodeRefundReqGone     = codes.New("SV-PAY-ERR-0051", "payment.refund_request_gone", codes.SevConflict, http.StatusConflict)
)

func init() {
	for k, v := range map[string]string{
		"payment.refund_requested":    "Refund requested. Someone else needs to approve it.",
		"payment.refund_request_list": "OK",
		"payment.refund_decided":      "Done.",
		"payment.refund_self_approve": "You can't approve a refund you requested yourself.",
		"payment.refund_request_gone": "That request was already decided or doesn't exist.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

// RefundRequestView is one request on the wire.
type RefundRequestView struct {
	ID          string  `json:"id"`
	PaymentID   string  `json:"paymentId"`
	AmountMinor *int64  `json:"amountMinor"`
	Reason      *string `json:"reason"`
	RequestedBy string  `json:"requestedBy"`
	Status      string  `json:"status"`
	DecidedBy   *string `json:"decidedBy"`
	CreatedAt   string  `json:"createdAt"`
}

func toRefundRequestView(r db.RefundRequest) RefundRequestView {
	v := RefundRequestView{ID: r.ID.String(), PaymentID: r.PaymentID.String(), AmountMinor: r.AmountMinor, Reason: r.Reason,
		RequestedBy: r.RequestedBy.String(), Status: r.Status, CreatedAt: r.CreatedAt.UTC().Format("2006-01-02T15:04:05Z")}
	if r.DecidedBy.Valid {
		s := uuid.UUID(r.DecidedBy.Bytes).String()
		v.DecidedBy = &s
	}
	return v
}

// ApprovalPolicy tells the module whether refunds in a business need a second person (the plan feature
// AND the business's own setting). nil means never.
type ApprovalPolicy func(ctx context.Context, businessID uuid.UUID) bool

type refundRequests struct {
	q      *db.Queries
	svc    *service
	policy ApprovalPolicy
}

func newRefundRequests(pool *pgxpool.Pool, svc *service, policy ApprovalPolicy) *refundRequests {
	return &refundRequests{q: db.New(pool), svc: svc, policy: policy}
}

func (r *refundRequests) required(ctx context.Context, biz uuid.UUID) bool {
	return r != nil && r.policy != nil && r.policy(ctx, biz)
}

func (r *refundRequests) create(ctx context.Context, biz, by uuid.UUID, req RefundReq) httpx.ServiceResult[RefundRequestView] {
	pid, err := uuid.Parse(strings.TrimSpace(req.PaymentID))
	if err != nil {
		return httpx.Err[RefundRequestView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"paymentId": "invalid"}))
	}
	if _, found, gerr := r.svc.repo.GetPayment(ctx, biz, pid); gerr != nil || !found { // tenant scope: only this business's payments
		return httpx.Err[RefundRequestView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"paymentId": "not found"}))
	}
	row, ierr := r.q.InsertRefundRequest(ctx, db.InsertRefundRequestParams{BusinessID: biz, PaymentID: pid, AmountMinor: req.AmountMinor, RequestedBy: by})
	if ierr != nil {
		return httpx.Err[RefundRequestView](httpx.NewFailure(CodePersist).WithDiagnostic("insert refund request: " + ierr.Error()))
	}
	return httpx.Ok(toRefundRequestView(row), CodeRefundRequested)
}

func (r *refundRequests) list(ctx context.Context, biz uuid.UUID, status string) httpx.ServiceResult[[]RefundRequestView] {
	var st *string
	if status != "" {
		st = &status
	}
	rows, err := r.q.ListRefundRequests(ctx, db.ListRefundRequestsParams{BusinessID: biz, Status: st})
	if err != nil {
		return httpx.Err[[]RefundRequestView](httpx.NewFailure(CodePersist).WithDiagnostic("list refund requests: " + err.Error()))
	}
	out := make([]RefundRequestView, 0, len(rows))
	for _, x := range rows {
		out = append(out, toRefundRequestView(x))
	}
	return httpx.Ok(out, CodeRefundRequestList)
}

// decide approves or rejects. The approver can never be the requester. Approving runs the real refund.
func (r *refundRequests) decide(ctx context.Context, biz, id, by uuid.UUID, approve bool) httpx.ServiceResult[RefundRequestView] {
	cur, err := r.q.GetRefundRequest(ctx, db.GetRefundRequestParams{ID: id, BusinessID: biz})
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.Err[RefundRequestView](httpx.NewFailure(CodeRefundReqGone))
	}
	if err != nil {
		return httpx.Err[RefundRequestView](httpx.NewFailure(CodePersist).WithDiagnostic("get refund request: " + err.Error()))
	}
	if cur.RequestedBy == by {
		return httpx.Err[RefundRequestView](httpx.NewFailure(CodeRefundSelfApprove))
	}
	if cur.Status != "pending" {
		return httpx.Err[RefundRequestView](httpx.NewFailure(CodeRefundReqGone))
	}
	if approve {
		res := r.svc.Refund(ctx, biz, RefundReq{PaymentID: cur.PaymentID.String(), AmountMinor: cur.AmountMinor})
		if !res.IsOk() {
			return httpx.Err[RefundRequestView](*res.Failure())
		}
	}
	status := "rejected"
	if approve {
		status = "approved"
	}
	row, derr := r.q.DecideRefundRequest(ctx, db.DecideRefundRequestParams{ID: id, BusinessID: biz, Status: status, DecidedBy: pgUUID(by)})
	if derr != nil {
		return httpx.Err[RefundRequestView](httpx.NewFailure(CodeRefundReqGone))
	}
	return httpx.Ok(toRefundRequestView(row), CodeRefundDecided)
}

// --- HTTP ---

func (m *Module) refundOrRequest(c *gin.Context) {
	biz, user, ok := m.controller.bizUser(c)
	if !ok {
		return
	}
	var req RefundReq
	if !m.controller.bindJSON(c, &req) {
		return
	}
	if m.refundReqs.required(c.Request.Context(), biz) {
		httpx.Result(m.ru, c, m.refundReqs.create(c.Request.Context(), biz, user, req))
		return
	}
	httpx.Result(m.ru, c, m.svc.Refund(c.Request.Context(), biz, req))
}

func (m *Module) listRefundRequests(c *gin.Context) {
	biz, _, ok := m.controller.bizUser(c)
	if !ok {
		return
	}
	httpx.Result(m.ru, c, m.refundReqs.list(c.Request.Context(), biz, strings.TrimSpace(c.Query("status"))))
}

func (m *Module) decideRefundRequest(approve bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		biz, user, ok := m.controller.bizUser(c)
		if !ok {
			return
		}
		id, perr := uuid.Parse(c.Param("id"))
		if perr != nil {
			m.ru.FailCode(c, CodeValidation)
			return
		}
		httpx.Result(m.ru, c, m.refundReqs.decide(c.Request.Context(), biz, id, user, approve))
	}
}

func pgUUID(id uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: id, Valid: true} }
