package support

import (
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"context"
	"log/slog"
	"strconv"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"
	"servd/backend/internal/platform/outbox"
	"servd/backend/internal/platform/providers"
	"servd/backend/internal/platform/transactional"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type pgRepo struct{ q *db.Queries }

func (r pgRepo) Create(ctx context.Context, p db.CreateSupportRequestParams) (db.SupportRequest, error) {
	return r.q.CreateSupportRequest(ctx, p)
}
func (r pgRepo) AddMessage(ctx context.Context, p db.CreateSupportMessageParams) (db.SupportMessage, error) {
	return r.q.CreateSupportMessage(ctx, p)
}
func (r pgRepo) Messages(ctx context.Context, ticketID uuid.UUID) ([]db.SupportMessage, error) {
	return r.q.ListSupportMessages(ctx, ticketID)
}
func (r pgRepo) Touch(ctx context.Context, id uuid.UUID, status *string) (db.SupportRequest, error) {
	return r.q.TouchSupportTicket(ctx, db.TouchSupportTicketParams{ID: id, Status: status})
}
func (r pgRepo) SetStatus(ctx context.Context, id uuid.UUID, status string) (db.SupportRequest, error) {
	return r.q.SetSupportTicketStatus(ctx, db.SetSupportTicketStatusParams{ID: id, Status: status})
}
func (r pgRepo) SetAssignee(ctx context.Context, id uuid.UUID, assignee *uuid.UUID) (db.SupportRequest, error) {
	a := pgUUID(uuid.Nil)
	if assignee != nil {
		a = pgUUID(*assignee)
	}
	return r.q.SetSupportTicketAssignee(ctx, db.SetSupportTicketAssigneeParams{ID: id, AssigneeID: a})
}
func (r pgRepo) Get(ctx context.Context, id uuid.UUID) (db.SupportRequest, bool, error) {
	t, err := r.q.GetSupportTicket(ctx, id)
	if err == pgx.ErrNoRows {
		return db.SupportRequest{}, false, nil
	}
	return t, err == nil, err
}
func (r pgRepo) GetForUser(ctx context.Context, id, userID uuid.UUID) (db.SupportRequest, bool, error) {
	t, err := r.q.GetUserSupportTicket(ctx, db.GetUserSupportTicketParams{ID: id, UserID: pgUUID(userID)})
	if err == pgx.ErrNoRows {
		return db.SupportRequest{}, false, nil
	}
	return t, err == nil, err
}
func (r pgRepo) ListForUser(ctx context.Context, userID uuid.UUID) ([]db.ListUserSupportTicketsRow, error) {
	return r.q.ListUserSupportTickets(ctx, pgUUID(userID))
}
func (r pgRepo) MarkRead(ctx context.Context, id, userID uuid.UUID) error {
	return r.q.MarkSupportTicketRead(ctx, db.MarkSupportTicketReadParams{ID: id, UserID: pgUUID(userID)})
}
func (r pgRepo) UnreadCount(ctx context.Context, userID uuid.UUID) (int64, error) {
	return r.q.CountUserUnreadSupportTickets(ctx, pgUUID(userID))
}
func (r pgRepo) ListAdmin(ctx context.Context, p db.ListSupportTicketsAdminParams) ([]db.ListSupportTicketsAdminRow, error) {
	return r.q.ListSupportTicketsAdmin(ctx, p)
}
func (r pgRepo) StatusCounts(ctx context.Context) (map[string]int64, error) {
	rows, err := r.q.CountSupportTicketsByStatus(ctx)
	out := map[string]int64{}
	for _, row := range rows {
		out[row.Status] = row.N
	}
	return out, err
}
func (r pgRepo) AddNote(ctx context.Context, p db.CreateSupportNoteParams) (db.SupportNote, error) {
	return r.q.CreateSupportNote(ctx, p)
}
func (r pgRepo) Notes(ctx context.Context, ticketID uuid.UUID) ([]db.SupportNote, error) {
	return r.q.ListSupportNotes(ctx, ticketID)
}
func (r pgRepo) UserContact(ctx context.Context, userID uuid.UUID) (string, string, error) {
	row, err := r.q.SupportUserContact(ctx, userID)
	return row.Name, row.Email, err
}

// EmailResolver is the slice of the provider registry the mailer needs.
type EmailResolver interface {
	Email(ctx context.Context) (providers.Emailer, error)
}

// providerMailer sends mail through the active email provider — in the background with its own timeout,
// so a slow/failing provider never holds up (or fails) the request that triggered it.
type providerMailer struct {
	em        EmailResolver
	assetBase string
	siteURL   string
	log       *slog.Logger
}

func (m providerMailer) Send(_ context.Context, to []string, subject, text string) {
	if len(to) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		sender, err := m.em.Email(ctx)
		if err != nil {
			m.log.Warn("support email: no provider", "err", err.Error())
			return
		}
		if err := sender.SendEmail(ctx, providers.Email{To: to, Subject: subject, Text: text}); err != nil {
			m.log.Warn("support email: send failed", "subject", subject, "err", err.Error())
		}
	}()
}

// SendDesigned renders a designed transactional template (support ack/reply) and sends it. Best-effort,
// background. The caller passes the typed data for kind; this injects the asset host + site URL.
func (m providerMailer) SendDesigned(_ context.Context, to []string, kind string, data any) {
	if len(to) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		r, err := transactional.Render(kind, data)
		if err != nil {
			m.log.Warn("support email: render failed", "kind", kind, "err", err.Error())
			return
		}
		sender, err := m.em.Email(ctx)
		if err != nil {
			m.log.Warn("support email: no provider", "err", err.Error())
			return
		}
		if err := sender.SendEmail(ctx, providers.Email{To: to, Subject: r.Subject, HTML: r.HTML, Text: r.Text}); err != nil {
			m.log.Warn("support email: send failed", "kind", kind, "err", err.Error())
		}
	}()
}

// outboxNotifier raises a business-scoped event (→ SSE) through the transactional outbox.
type outboxNotifier struct{ pool *pgxpool.Pool }

func (n outboxNotifier) Notify(ctx context.Context, businessID uuid.UUID, kind string, payload any) error {
	return outbox.Enqueue(ctx, n.pool, kind, &businessID, nil, payload)
}

// UserPrincipalFunc reads the signed-in user off the request (owner OR staff audience).
type UserPrincipalFunc func(c *gin.Context) (userID, businessID uuid.UUID, ok bool)

// AdminPrincipalFunc reads the signed-in team member (id + display name).
type AdminPrincipalFunc func(c *gin.Context) (Admin, bool)

// Deps are injected by the composition root.
type Deps struct {
	Pool *pgxpool.Pool
	RU   *httpx.ResponseUtil
	Log  *slog.Logger

	// Email: the provider registry, the team inbox addresses and the app link base for reply emails. All optional.
	Email          EmailResolver
	TeamRecipients []string
	AppURL         string
	AssetBase      string // email asset host (…/email), for designed customer emails
	SiteURL        string // https://getservd.io, for designed customer emails

	// Signed-in users (any audience) — their own tickets only.
	Auth          gin.HandlerFunc
	OptionalAuth  gin.HandlerFunc // attaches the principal when a token is present (public create keeps working signed out)
	UserPrincipal UserPrincipalFunc

	// The team inbox (aud:admin + admin:support).
	AdminAuth      gin.HandlerFunc
	RequireSupport gin.HandlerFunc
	AdminPrincipal AdminPrincipalFunc
}

// Module is the assembled support feature.
type Module struct {
	svc Service
	ru  *httpx.ResponseUtil
	d   Deps
}

func New(d Deps) *Module {
	svc := NewService(pgRepo{q: db.New(d.Pool)}, d.Log)
	if d.Email != nil {
		svc.WithMail(providerMailer{em: d.Email, assetBase: d.AssetBase, siteURL: d.SiteURL, log: d.Log}, d.TeamRecipients, d.AppURL)
	}
	svc.WithNotifier(outboxNotifier{pool: d.Pool})
	return &Module{svc: svc, ru: d.RU, d: d}
}

func (m *Module) Init(ctx context.Context) error { return messages.MustHave(requiredMessageKeys()...) }

// Register mounts: the public POST /support/requests (per-IP rate-limited, works signed out and links the ticket to
// the user when a token is present), the signed-in user's own tickets under /support/tickets, and the team inbox
// under /admin/support.
func (m *Module) Register(r *gin.RouterGroup, mw ...gin.HandlerFunc) {
	h := append([]gin.HandlerFunc{cosmos.Public()}, mw...)
	if m.d.OptionalAuth != nil {
		h = append(h, m.d.OptionalAuth)
	}
	h = append(h, m.create)
	r.POST("/support/requests", h...)

	if m.d.Auth != nil {
		me := r.Group("/support", m.d.Auth)
		me.GET("/tickets", cosmos.Require(catalogue.PermSupportTicketsList), m.myTickets)
		me.GET("/prefill", cosmos.Require(catalogue.PermSupportTicketsList), m.prefill)
		me.GET("/unread", cosmos.Require(catalogue.PermSupportTicketsList), m.unread)
		me.GET("/tickets/:id", cosmos.Require(catalogue.PermSupportTicketsView), m.myThread)
		me.POST("/tickets/:id/messages", cosmos.Require(catalogue.PermSupportTicketsReply), m.myReply)
		me.POST("/tickets/:id/resolve", cosmos.Require(catalogue.PermSupportTicketsResolve), m.myResolve(true))
		me.POST("/tickets/:id/reopen", cosmos.Require(catalogue.PermSupportTicketsResolve), m.myResolve(false))
	}
	if m.d.AdminAuth != nil && m.d.RequireSupport != nil {
		ad := r.Group("/admin/support", m.d.AdminAuth, m.d.RequireSupport)
		ad.GET("/tickets",  cosmos.Require(catalogue.PermAdminSupportList),m.adminList)
		ad.GET("/tickets/:id",  cosmos.Require(catalogue.PermAdminSupportList),m.adminDetail)
		ad.POST("/tickets/:id/reply",  cosmos.Require(catalogue.PermAdminSupportReply),m.adminReply)
		ad.PATCH("/tickets/:id",  cosmos.Require(catalogue.PermAdminSupportUpdate),m.adminUpdate)
		ad.POST("/tickets/:id/notes",  cosmos.Require(catalogue.PermAdminSupportNote),m.adminNote)
	}
}

func (m *Module) sender(c *gin.Context) Sender {
	if m.d.UserPrincipal == nil {
		return Sender{}
	}
	if u, b, ok := m.d.UserPrincipal(c); ok {
		return Sender{UserID: u, BusinessID: b}
	}
	return Sender{}
}

func (m *Module) ticketID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		m.ru.FailCode(c, codes.ReqValidation)
		return uuid.Nil, false
	}
	return id, true
}

func (m *Module) create(c *gin.Context) {
	var in CreateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		m.ru.Fail(c, httpx.NewFailure(codes.ReqMalformed).WithDiagnostic(err.Error()))
		return
	}
	httpx.Result(m.ru, c, m.svc.Create(c.Request.Context(), m.sender(c), in))
}

func (m *Module) myTickets(c *gin.Context) {
	httpx.Result(m.ru, c, m.svc.MyTickets(c.Request.Context(), m.sender(c)))
}
func (m *Module) prefill(c *gin.Context) {
	httpx.Result(m.ru, c, m.svc.Prefill(c.Request.Context(), m.sender(c)))
}
func (m *Module) unread(c *gin.Context) {
	httpx.Result(m.ru, c, m.svc.MyUnread(c.Request.Context(), m.sender(c)))
}
func (m *Module) myThread(c *gin.Context) {
	if id, ok := m.ticketID(c); ok {
		httpx.Result(m.ru, c, m.svc.MyThread(c.Request.Context(), m.sender(c), id))
	}
}
func (m *Module) myReply(c *gin.Context) {
	id, ok := m.ticketID(c)
	if !ok {
		return
	}
	var in ReplyInput
	if err := c.ShouldBindJSON(&in); err != nil {
		m.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	httpx.Result(m.ru, c, m.svc.MyReply(c.Request.Context(), m.sender(c), id, in))
}
func (m *Module) myResolve(resolved bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if id, ok := m.ticketID(c); ok {
			httpx.Result(m.ru, c, m.svc.MyResolve(c.Request.Context(), m.sender(c), id, resolved))
		}
	}
}

func (m *Module) admin(c *gin.Context) (Admin, bool) {
	if m.d.AdminPrincipal == nil {
		m.ru.FailCode(c, codes.Unauthorized)
		return Admin{}, false
	}
	a, ok := m.d.AdminPrincipal(c)
	if !ok {
		m.ru.FailCode(c, codes.Unauthorized)
	}
	return a, ok
}

func (m *Module) adminList(c *gin.Context) {
	page, _ := strconv.Atoi(c.Query("page"))
	httpx.Result(m.ru, c, m.svc.AdminList(c.Request.Context(), c.Query("status"), c.Query("assignee"), c.Query("q"), int32(page)))
}
func (m *Module) adminDetail(c *gin.Context) {
	if id, ok := m.ticketID(c); ok {
		httpx.Result(m.ru, c, m.svc.AdminDetail(c.Request.Context(), id))
	}
}
func (m *Module) adminReply(c *gin.Context) {
	id, ok := m.ticketID(c)
	if !ok {
		return
	}
	who, ok := m.admin(c)
	if !ok {
		return
	}
	var in ReplyInput
	if err := c.ShouldBindJSON(&in); err != nil {
		m.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	httpx.Result(m.ru, c, m.svc.AdminReply(c.Request.Context(), who, id, in))
}
func (m *Module) adminUpdate(c *gin.Context) {
	id, ok := m.ticketID(c)
	if !ok {
		return
	}
	var in UpdateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		m.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	httpx.Result(m.ru, c, m.svc.AdminUpdate(c.Request.Context(), id, in))
}
func (m *Module) adminNote(c *gin.Context) {
	id, ok := m.ticketID(c)
	if !ok {
		return
	}
	who, ok := m.admin(c)
	if !ok {
		return
	}
	var in NoteInput
	if err := c.ShouldBindJSON(&in); err != nil {
		m.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	httpx.Result(m.ru, c, m.svc.AdminNote(c.Request.Context(), who, id, in))
}
