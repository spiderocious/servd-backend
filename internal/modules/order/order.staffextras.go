package order

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"
)

// Two staff actions added by sprint 022 (D22-37): editing a live order's note/guest name (order.edit — the
// order's lines and money are never touched, because an order is immutable once placed and has one
// ticket), and a printable bill (payment.bill.print).
var (
	CodeOrderEdited  = codes.New("SV-ORD-OK-0060", "order.edited", codes.SevOK, http.StatusOK)
	CodeBillReady    = codes.New("SV-ORD-OK-0061", "order.bill_ready", codes.SevOK, http.StatusOK)
	CodeOrderNotLive = codes.New("SV-ORD-ERR-0050", "order.not_editable", codes.SevConflict, http.StatusConflict)
)

func init() {
	for k, v := range map[string]string{
		"order.edited":       "Order updated.",
		"order.bill_ready":   "OK",
		"order.not_editable": "That order is already served or cancelled, so it can't be changed.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

// EditOrderReq changes an order's note and/or guest name. Nil fields are left alone.
type EditOrderReq struct {
	Note      *string `json:"note"`
	GuestName *string `json:"guestName"`
}

// BillView is what a printed or shared bill shows.
type BillView struct {
	BusinessName string    `json:"businessName"`
	Order        OrderView `json:"order"`
	PrintedAt    string    `json:"printedAt"`
}

type staffExtras struct {
	q    *db.Queries
	repo Repository
	ru   *httpx.ResponseUtil
}

func newStaffExtras(pool *pgxpool.Pool, repo Repository, ru *httpx.ResponseUtil) *staffExtras {
	return &staffExtras{q: db.New(pool), repo: repo, ru: ru}
}

func (x *staffExtras) edit(c *gin.Context, biz, id uuid.UUID, req EditOrderReq) {
	ctx := c.Request.Context()
	cur, found, err := x.repo.GetOrder(ctx, biz, id)
	if err != nil || !found {
		x.ru.FailCode(c, CodeOrderNotFound)
		return
	}
	note, name := cur.Note, cur.GuestName
	if req.Note != nil {
		n := strings.TrimSpace(*req.Note)
		if hasControlChars(&n) {
			x.ru.FailCode(c, CodeValidation)
			return
		}
		if n == "" {
			note = nil
		} else {
			note = &n
		}
	}
	if req.GuestName != nil {
		g, ok := cleanGuestName(req.GuestName)
		if !ok {
			x.ru.FailCode(c, CodeValidation)
			return
		}
		name = g
	}
	row, uerr := x.q.EditOrderDetails(ctx, db.EditOrderDetailsParams{ID: id, BusinessID: biz, Note: note, GuestName: name})
	if errors.Is(uerr, pgx.ErrNoRows) {
		x.ru.FailCode(c, CodeOrderNotLive)
		return
	}
	if uerr != nil {
		x.ru.FailCode(c, CodePersist)
		return
	}
	lines, _ := x.repo.ListOrderLines(ctx, row.ID)
	x.ru.OK(c, CodeOrderEdited, toOrderView(row, lines))
}

func (x *staffExtras) bill(c *gin.Context, biz, id uuid.UUID) {
	ctx := c.Request.Context()
	o, found, err := x.repo.GetOrder(ctx, biz, id)
	if err != nil || !found {
		x.ru.FailCode(c, CodeOrderNotFound)
		return
	}
	lines, _ := x.repo.ListOrderLines(ctx, o.ID)
	b, berr := x.q.GetBusiness(ctx, biz)
	name := ""
	if berr == nil {
		name = b.Name
	}
	x.ru.OK(c, CodeBillReady, BillView{BusinessName: name, Order: toOrderView(o, lines), PrintedAt: time.Now().UTC().Format(time.RFC3339)})
}

var _ = context.Background
