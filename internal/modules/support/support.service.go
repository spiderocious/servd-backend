package support

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/transactional"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// Repository is the Postgres seam.
type Repository interface {
	Create(ctx context.Context, p db.CreateSupportRequestParams) (db.SupportRequest, error)
	AddMessage(ctx context.Context, p db.CreateSupportMessageParams) (db.SupportMessage, error)
	Messages(ctx context.Context, ticketID uuid.UUID) ([]db.SupportMessage, error)
	Touch(ctx context.Context, id uuid.UUID, status *string) (db.SupportRequest, error)
	SetStatus(ctx context.Context, id uuid.UUID, status string) (db.SupportRequest, error)
	SetAssignee(ctx context.Context, id uuid.UUID, assignee *uuid.UUID) (db.SupportRequest, error)
	Get(ctx context.Context, id uuid.UUID) (db.SupportRequest, bool, error)
	GetForUser(ctx context.Context, id, userID uuid.UUID) (db.SupportRequest, bool, error)
	ListForUser(ctx context.Context, userID uuid.UUID) ([]db.ListUserSupportTicketsRow, error)
	MarkRead(ctx context.Context, id, userID uuid.UUID) error
	UnreadCount(ctx context.Context, userID uuid.UUID) (int64, error)
	ListAdmin(ctx context.Context, p db.ListSupportTicketsAdminParams) ([]db.ListSupportTicketsAdminRow, error)
	StatusCounts(ctx context.Context) (map[string]int64, error)
	AddNote(ctx context.Context, p db.CreateSupportNoteParams) (db.SupportNote, error)
	Notes(ctx context.Context, ticketID uuid.UUID) ([]db.SupportNote, error)
	UserContact(ctx context.Context, userID uuid.UUID) (name, email string, err error)
}

// Mailer sends email best-effort (never blocks a request on the provider). Send is plain-text (team
// inbox); SendDesigned renders a designed transactional template (customer-facing ack/reply).
type Mailer interface {
	Send(ctx context.Context, to []string, subject, text string)
	SendDesigned(ctx context.Context, to []string, kind string, data any)
}

// Notifier tells a business's open apps something changed (the unread badge) — an outbox event → SSE.
type Notifier interface {
	Notify(ctx context.Context, businessID uuid.UUID, kind string, payload any) error
}

// Sender identifies who is writing (the signed-in user, or "" for a signed-out visitor).
type Sender struct {
	UserID     uuid.UUID
	BusinessID uuid.UUID
}

// Admin identifies the team member acting.
type Admin struct {
	ID   uuid.UUID
	Name string
}

// Service is the support ticket feature.
type Service interface {
	Create(ctx context.Context, from Sender, in CreateInput) httpx.ServiceResult[View]
	Prefill(ctx context.Context, from Sender) httpx.ServiceResult[PrefillView]
	MyTickets(ctx context.Context, from Sender) httpx.ServiceResult[[]TicketView]
	MyThread(ctx context.Context, from Sender, id uuid.UUID) httpx.ServiceResult[ThreadView]
	MyReply(ctx context.Context, from Sender, id uuid.UUID, in ReplyInput) httpx.ServiceResult[ThreadView]
	MyResolve(ctx context.Context, from Sender, id uuid.UUID, resolved bool) httpx.ServiceResult[ThreadView]
	MyUnread(ctx context.Context, from Sender) httpx.ServiceResult[UnreadView]

	AdminList(ctx context.Context, status, assignee, search string, page int32) httpx.ServiceResult[AdminListView]
	AdminDetail(ctx context.Context, id uuid.UUID) httpx.ServiceResult[AdminDetailView]
	AdminReply(ctx context.Context, who Admin, id uuid.UUID, in ReplyInput) httpx.ServiceResult[AdminDetailView]
	AdminUpdate(ctx context.Context, id uuid.UUID, in UpdateInput) httpx.ServiceResult[AdminDetailView]
	AdminNote(ctx context.Context, who Admin, id uuid.UUID, in NoteInput) httpx.ServiceResult[AdminDetailView]
}

type service struct {
	repo   Repository
	log    *slog.Logger
	mail   Mailer
	notify Notifier
	team   []string
	appURL string // where a user opens their conversation (the owner app)
}

// NewService builds the service. mail/notify may be nil (tests, or a deploy without email): the ticket still works.
func NewService(repo Repository, log *slog.Logger) *service { return &service{repo: repo, log: log} }

// WithMail wires the outbound email (team inbox addresses + the user-facing link base).
func (s *service) WithMail(m Mailer, team []string, appURL string) *service {
	s.mail, s.team, s.appURL = m, team, strings.TrimRight(appURL, "/")
	return s
}

// WithNotifier wires the live "reply arrived" event.
func (s *service) WithNotifier(n Notifier) *service { s.notify = n; return s }

func fail[T any](c httpx.Failure) httpx.ServiceResult[T] { return httpx.Err[T](c) }

func validate(in CreateInput) map[string]string {
	f := map[string]string{}
	if n := utf8.RuneCountInString(strings.TrimSpace(in.Name)); n < 1 || n > 120 {
		f["name"] = "Tell us your name."
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(in.Contact)); n < 3 || n > 160 {
		f["contact"] = "Add an email address or phone number we can reach you on."
	}
	if !topics[in.Topic] {
		f["topic"] = "Pick what this is about."
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(in.Message)); n < 10 || n > 4000 {
		f["message"] = "Tell us what happened (at least a sentence)."
	}
	if af := validateAttachments(in.Attachments); af != "" {
		f["attachments"] = af
	}
	return f
}

func validateAttachments(a []string) string {
	if len(a) > 3 {
		return "You can add up to 3 screenshots."
	}
	for _, u := range a {
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			return "That attachment isn’t valid."
		}
	}
	return ""
}

func attJSON(a []string) string {
	if a == nil {
		a = []string{}
	}
	b, _ := json.Marshal(a)
	return string(b)
}

func attList(raw string) []string {
	out := []string{}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func pgUUID(id uuid.UUID) pgtype.UUID {
	if id == uuid.Nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: id, Valid: true}
}

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if utf8.RuneCountInString(s) > 90 {
		s = string([]rune(s)[:90]) + "…"
	}
	return s
}

func looksLikeEmail(s string) bool { return strings.Contains(s, "@") && strings.Contains(s, ".") }

// ---- create ----

func (s *service) Create(ctx context.Context, from Sender, in CreateInput) httpx.ServiceResult[View] {
	if f := validate(in); len(f) > 0 {
		return httpx.Err[View](httpx.NewFailure(CodeValidation).WithFields(f))
	}
	src := in.SourceApp
	if !sourceApps[src] {
		src = ""
	}
	ctxLine := strings.TrimSpace(in.Context)
	if utf8.RuneCountInString(ctxLine) > 500 {
		ctxLine = string([]rune(ctxLine)[:500])
	}
	name, contact, msg := strings.TrimSpace(in.Name), strings.TrimSpace(in.Contact), strings.TrimSpace(in.Message)
	row, err := s.repo.Create(ctx, db.CreateSupportRequestParams{
		Name: name, Contact: contact, Topic: in.Topic, Message: msg, Context: ctxLine,
		Attachments: attJSON(in.Attachments), SourceApp: src, UserID: pgUUID(from.UserID), BusinessID: pgUUID(from.BusinessID),
	})
	if err != nil {
		return httpx.Err[View](httpx.NewFailure(CodePersist).WithDiagnostic("create support request: " + err.Error()))
	}
	if _, err := s.repo.AddMessage(ctx, db.CreateSupportMessageParams{
		TicketID: row.ID, AuthorKind: "user", AuthorID: pgUUID(from.UserID), AuthorName: name, Body: msg, Attachments: attJSON(in.Attachments),
	}); err != nil {
		return httpx.Err[View](httpx.NewFailure(CodePersist).WithDiagnostic("create support message: " + err.Error()))
	}
	s.log.Info("support request received", "ref", row.Ref, "topic", row.Topic, "source", row.SourceApp, "signedIn", from.UserID != uuid.Nil)

	// Emails (best-effort): the team gets the full details; the sender gets a confirmation with their reference.
	if s.mail != nil {
		team := fmt.Sprintf("New support request %s (%s)\n\nFrom: %s <%s>\nTopic: %s\nApp: %s\n\n%s\n", row.Ref, topicLabels[row.Topic], name, contact, topicLabels[row.Topic], src, msg)
		if ctxLine != "" {
			team += "\nDetails: " + ctxLine + "\n"
		}
		for _, a := range in.Attachments {
			team += "\nScreenshot: " + a
		}
		s.mail.Send(ctx, s.team, fmt.Sprintf("[Support %s] %s — %s", row.Ref, topicLabels[row.Topic], name), team)
		if to := s.senderEmail(ctx, from, contact); to != "" {
			s.mail.SendDesigned(ctx, []string{to}, "20-support-ack", transactional.SupportAckData{
				Common:    transactional.Common{Name: firstName(name)},
				Reference: row.Ref,
				Message:   msg,
			})
		}
	}
	v := View{Ref: row.Ref, Name: row.Name}
	if from.UserID != uuid.Nil {
		v.ID = row.ID.String()
	}
	return httpx.Ok(v, CodeReceived)
}

// senderEmail is the address to confirm/reply to: the signed-in user's account email, else the contact if it is one.
func (s *service) senderEmail(ctx context.Context, from Sender, contact string) string {
	if from.UserID != uuid.Nil {
		if _, email, err := s.repo.UserContact(ctx, from.UserID); err == nil && email != "" {
			return email
		}
	}
	if looksLikeEmail(contact) {
		return contact
	}
	return ""
}

func (s *service) Prefill(ctx context.Context, from Sender) httpx.ServiceResult[PrefillView] {
	if from.UserID == uuid.Nil {
		return httpx.Ok(PrefillView{}, CodeTicket)
	}
	name, email, err := s.repo.UserContact(ctx, from.UserID)
	if err != nil {
		return httpx.Ok(PrefillView{}, CodeTicket)
	}
	return httpx.Ok(PrefillView{Name: name, Contact: email}, CodeTicket)
}

// ---- the user's own tickets ----

func ticketView(t db.SupportRequest, preview, lastAuthor string, unread bool) TicketView {
	return TicketView{
		ID: t.ID.String(), Ref: t.Ref, Topic: t.Topic, Subject: firstLine(t.Message), Status: t.Status,
		Preview: firstLine(preview), LastAuthor: lastAuthor, Unread: unread,
		CreatedAt: iso(t.CreatedAt), LastMessageAt: iso(t.LastMessageAt),
	}
}

func messageViews(rows []db.SupportMessage) []MessageView {
	out := make([]MessageView, 0, len(rows))
	for _, m := range rows {
		out = append(out, MessageView{
			ID: m.ID.String(), AuthorKind: m.AuthorKind, AuthorName: m.AuthorName, Body: m.Body,
			Attachments: attList(m.Attachments), CreatedAt: iso(m.CreatedAt),
		})
	}
	return out
}

func (s *service) MyTickets(ctx context.Context, from Sender) httpx.ServiceResult[[]TicketView] {
	if from.UserID == uuid.Nil {
		return httpx.Ok([]TicketView{}, CodeTicketList)
	}
	rows, err := s.repo.ListForUser(ctx, from.UserID)
	if err != nil {
		return httpx.Err[[]TicketView](httpx.NewFailure(CodePersist).WithDiagnostic("list tickets: " + err.Error()))
	}
	out := make([]TicketView, 0, len(rows))
	for _, r := range rows {
		t := db.SupportRequest{ID: r.ID, Ref: r.Ref, Topic: r.Topic, Message: r.Message, Status: r.Status, CreatedAt: r.CreatedAt, LastMessageAt: r.LastMessageAt}
		out = append(out, ticketView(t, r.LastBody, r.LastAuthor, r.Unread))
	}
	return httpx.Ok(out, CodeTicketList)
}

// own resolves a ticket the caller owns; anyone else's is "not found" (never a hint that it exists).
func (s *service) own(ctx context.Context, from Sender, id uuid.UUID) (db.SupportRequest, *httpx.Failure) {
	if from.UserID == uuid.Nil {
		f := httpx.NewFailure(CodeTicketNotFound)
		return db.SupportRequest{}, &f
	}
	t, ok, err := s.repo.GetForUser(ctx, id, from.UserID)
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("get ticket: " + err.Error())
		return db.SupportRequest{}, &f
	}
	if !ok {
		f := httpx.NewFailure(CodeTicketNotFound)
		return db.SupportRequest{}, &f
	}
	return t, nil
}

func (s *service) thread(ctx context.Context, t db.SupportRequest) (ThreadView, error) {
	msgs, err := s.repo.Messages(ctx, t.ID)
	if err != nil {
		return ThreadView{}, err
	}
	last, author := "", "user"
	if n := len(msgs); n > 0 {
		last, author = msgs[n-1].Body, msgs[n-1].AuthorKind
	}
	return ThreadView{Ticket: ticketView(t, last, author, false), Messages: messageViews(msgs)}, nil
}

func (s *service) MyThread(ctx context.Context, from Sender, id uuid.UUID) httpx.ServiceResult[ThreadView] {
	t, f := s.own(ctx, from, id)
	if f != nil {
		return httpx.Err[ThreadView](*f)
	}
	_ = s.repo.MarkRead(ctx, id, from.UserID) // opening the thread clears its unread badge
	tv, err := s.thread(ctx, t)
	if err != nil {
		return httpx.Err[ThreadView](httpx.NewFailure(CodePersist).WithDiagnostic("thread: " + err.Error()))
	}
	return httpx.Ok(tv, CodeTicket)
}

// MyReply adds the user's message. A reply moves the ticket back to Open (a resolved one is reopened).
func (s *service) MyReply(ctx context.Context, from Sender, id uuid.UUID, in ReplyInput) httpx.ServiceResult[ThreadView] {
	t, f := s.own(ctx, from, id)
	if f != nil {
		return httpx.Err[ThreadView](*f)
	}
	body := strings.TrimSpace(in.Body)
	fields := map[string]string{}
	if n := utf8.RuneCountInString(body); n < 1 || n > 4000 {
		fields["body"] = "Write a message."
	}
	if af := validateAttachments(in.Attachments); af != "" {
		fields["attachments"] = af
	}
	if len(fields) > 0 {
		return httpx.Err[ThreadView](httpx.NewFailure(CodeValidation).WithFields(fields))
	}
	name, _, _ := s.repo.UserContact(ctx, from.UserID)
	if name == "" {
		name = t.Name
	}
	if _, err := s.repo.AddMessage(ctx, db.CreateSupportMessageParams{
		TicketID: id, AuthorKind: "user", AuthorID: pgUUID(from.UserID), AuthorName: name, Body: body, Attachments: attJSON(in.Attachments),
	}); err != nil {
		return httpx.Err[ThreadView](httpx.NewFailure(CodePersist).WithDiagnostic("reply: " + err.Error()))
	}
	open := StatusOpen
	t2, err := s.repo.Touch(ctx, id, &open)
	if err != nil {
		return httpx.Err[ThreadView](httpx.NewFailure(CodePersist).WithDiagnostic("touch: " + err.Error()))
	}
	_ = s.repo.MarkRead(ctx, id, from.UserID)
	if s.mail != nil {
		s.mail.Send(ctx, s.team, fmt.Sprintf("[Support %s] Reply from %s", t2.Ref, name), fmt.Sprintf("%s replied on %s:\n\n%s\n", name, t2.Ref, body))
	}
	tv, err := s.thread(ctx, t2)
	if err != nil {
		return httpx.Err[ThreadView](httpx.NewFailure(CodePersist).WithDiagnostic("thread: " + err.Error()))
	}
	return httpx.Ok(tv, CodeReplied)
}

// MyResolve lets the user mark their own conversation resolved, or reopen it.
func (s *service) MyResolve(ctx context.Context, from Sender, id uuid.UUID, resolved bool) httpx.ServiceResult[ThreadView] {
	t, f := s.own(ctx, from, id)
	if f != nil {
		return httpx.Err[ThreadView](*f)
	}
	st := StatusOpen
	if resolved {
		st = StatusResolved
	}
	t2, err := s.repo.SetStatus(ctx, t.ID, st)
	if err != nil {
		return httpx.Err[ThreadView](httpx.NewFailure(CodePersist).WithDiagnostic("set status: " + err.Error()))
	}
	tv, err := s.thread(ctx, t2)
	if err != nil {
		return httpx.Err[ThreadView](httpx.NewFailure(CodePersist).WithDiagnostic("thread: " + err.Error()))
	}
	return httpx.Ok(tv, CodeTicketUpdated)
}

func (s *service) MyUnread(ctx context.Context, from Sender) httpx.ServiceResult[UnreadView] {
	if from.UserID == uuid.Nil {
		return httpx.Ok(UnreadView{}, CodeUnread)
	}
	n, err := s.repo.UnreadCount(ctx, from.UserID)
	if err != nil {
		return httpx.Err[UnreadView](httpx.NewFailure(CodePersist).WithDiagnostic("unread: " + err.Error()))
	}
	return httpx.Ok(UnreadView{Count: n}, CodeUnread)
}

// ---- the team inbox ----

const adminPageSize = 30

func adminView(t db.SupportRequest, preview, lastAuthor, assigneeName string) AdminTicketView {
	v := AdminTicketView{
		TicketView: ticketView(t, preview, lastAuthor, false),
		Name:       t.Name, Contact: t.Contact, SourceApp: t.SourceApp, AssigneeName: assigneeName,
	}
	if t.BusinessID.Valid {
		v.BusinessID = uuid.UUID(t.BusinessID.Bytes).String()
	}
	if t.AssigneeID.Valid {
		v.AssigneeID = uuid.UUID(t.AssigneeID.Bytes).String()
	}
	return v
}

func (s *service) AdminList(ctx context.Context, status, assignee, search string, page int32) httpx.ServiceResult[AdminListView] {
	p := db.ListSupportTicketsAdminParams{Lim: adminPageSize}
	if page > 1 {
		p.RowOffset = (page - 1) * adminPageSize
	}
	if statuses[status] {
		p.Status = &status
	}
	switch assignee {
	case "", "all":
	case "unassigned":
		t := true
		p.Unassigned = &t
	default:
		if id, err := uuid.Parse(assignee); err == nil {
			p.AssigneeID = pgUUID(id)
		}
	}
	if q := strings.TrimSpace(search); q != "" {
		p.Search = &q
	}
	rows, err := s.repo.ListAdmin(ctx, p)
	if err != nil {
		return httpx.Err[AdminListView](httpx.NewFailure(CodePersist).WithDiagnostic("list: " + err.Error()))
	}
	counts, err := s.repo.StatusCounts(ctx)
	if err != nil {
		return httpx.Err[AdminListView](httpx.NewFailure(CodePersist).WithDiagnostic("counts: " + err.Error()))
	}
	out := AdminListView{Tickets: make([]AdminTicketView, 0, len(rows)), Counts: counts}
	for _, r := range rows {
		t := db.SupportRequest{ID: r.ID, Ref: r.Ref, Name: r.Name, Contact: r.Contact, Topic: r.Topic, Message: r.Message, SourceApp: r.SourceApp,
			BusinessID: r.BusinessID, Status: r.Status, CreatedAt: r.CreatedAt, AssigneeID: r.AssigneeID, LastMessageAt: r.LastMessageAt}
		out.Tickets = append(out.Tickets, adminView(t, r.LastBody, r.LastAuthor, r.AssigneeName))
	}
	return httpx.Ok(out, CodeTicketList)
}

func (s *service) adminDetail(ctx context.Context, t db.SupportRequest) (AdminDetailView, error) {
	msgs, err := s.repo.Messages(ctx, t.ID)
	if err != nil {
		return AdminDetailView{}, err
	}
	notes, err := s.repo.Notes(ctx, t.ID)
	if err != nil {
		return AdminDetailView{}, err
	}
	last, author := "", "user"
	if n := len(msgs); n > 0 {
		last, author = msgs[n-1].Body, msgs[n-1].AuthorKind
	}
	nv := make([]NoteView, 0, len(notes))
	for _, n := range notes {
		nv = append(nv, NoteView{ID: n.ID.String(), AdminName: n.AdminName, Body: n.Body, CreatedAt: iso(n.CreatedAt)})
	}
	return AdminDetailView{Ticket: adminView(t, last, author, ""), Context: t.Context, Messages: messageViews(msgs), Notes: nv}, nil
}

func (s *service) loadAdmin(ctx context.Context, id uuid.UUID) (db.SupportRequest, *httpx.Failure) {
	t, ok, err := s.repo.Get(ctx, id)
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("get ticket: " + err.Error())
		return db.SupportRequest{}, &f
	}
	if !ok {
		f := httpx.NewFailure(CodeTicketNotFound)
		return db.SupportRequest{}, &f
	}
	return t, nil
}

func (s *service) AdminDetail(ctx context.Context, id uuid.UUID) httpx.ServiceResult[AdminDetailView] {
	t, f := s.loadAdmin(ctx, id)
	if f != nil {
		return httpx.Err[AdminDetailView](*f)
	}
	d, err := s.adminDetail(ctx, t)
	if err != nil {
		return httpx.Err[AdminDetailView](httpx.NewFailure(CodePersist).WithDiagnostic("detail: " + err.Error()))
	}
	return httpx.Ok(d, CodeTicket)
}

// AdminReply sends the team's reply: it joins the thread, moves the ticket to "Waiting on you", emails the sender and
// raises the live unread badge for their business.
func (s *service) AdminReply(ctx context.Context, who Admin, id uuid.UUID, in ReplyInput) httpx.ServiceResult[AdminDetailView] {
	_, f := s.loadAdmin(ctx, id)
	if f != nil {
		return httpx.Err[AdminDetailView](*f)
	}
	body := strings.TrimSpace(in.Body)
	if n := utf8.RuneCountInString(body); n < 1 || n > 4000 {
		return httpx.Err[AdminDetailView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"body": "Write a reply."}))
	}
	if _, err := s.repo.AddMessage(ctx, db.CreateSupportMessageParams{
		TicketID: id, AuthorKind: "admin", AuthorID: pgUUID(who.ID), AuthorName: who.Name, Body: body, Attachments: "[]",
	}); err != nil {
		return httpx.Err[AdminDetailView](httpx.NewFailure(CodePersist).WithDiagnostic("reply: " + err.Error()))
	}
	waiting := StatusWaitingYou
	t2, err := s.repo.Touch(ctx, id, &waiting)
	if err != nil {
		return httpx.Err[AdminDetailView](httpx.NewFailure(CodePersist).WithDiagnostic("touch: " + err.Error()))
	}
	// email the sender + light up their badge (best-effort)
	if s.mail != nil {
		owner := Sender{}
		if t2.UserID.Valid {
			owner.UserID = uuid.UUID(t2.UserID.Bytes)
		}
		if to := s.senderEmail(ctx, owner, t2.Contact); to != "" {
			s.mail.SendDesigned(ctx, []string{to}, "21-support-reply", transactional.SupportReplyData{
				Common:          transactional.Common{Name: firstName(t2.Name)},
				Reference:       t2.Ref,
				AgentName:       who.Name,
				Body:            body,
				ConversationURL: s.appURL + "/more", // appURL is already the owner app root (owner.getservd.io)
			})
		}
	}
	if s.notify != nil && t2.BusinessID.Valid {
		_ = s.notify.Notify(ctx, uuid.UUID(t2.BusinessID.Bytes), "support.ticket.reply", map[string]any{"ticketId": t2.ID.String(), "ref": t2.Ref})
	}
	d, err := s.adminDetail(ctx, t2)
	if err != nil {
		return httpx.Err[AdminDetailView](httpx.NewFailure(CodePersist).WithDiagnostic("detail: " + err.Error()))
	}
	return httpx.Ok(d, CodeReplied)
}

func (s *service) AdminUpdate(ctx context.Context, id uuid.UUID, in UpdateInput) httpx.ServiceResult[AdminDetailView] {
	t, f := s.loadAdmin(ctx, id)
	if f != nil {
		return httpx.Err[AdminDetailView](*f)
	}
	if in.Status != nil {
		if !statuses[*in.Status] {
			return fail[AdminDetailView](httpx.NewFailure(CodeBadStatus))
		}
	}
	if in.AssigneeID != nil && strings.TrimSpace(*in.AssigneeID) != "" {
		if _, err := uuid.Parse(strings.TrimSpace(*in.AssigneeID)); err != nil {
			return httpx.Err[AdminDetailView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"assigneeId": "invalid"}))
		}
	}
	var err error
	if in.Status != nil {
		if t, err = s.repo.SetStatus(ctx, id, *in.Status); err != nil {
			return httpx.Err[AdminDetailView](httpx.NewFailure(CodePersist).WithDiagnostic("status: " + err.Error()))
		}
	}
	if in.AssigneeID != nil {
		var a *uuid.UUID
		if v := strings.TrimSpace(*in.AssigneeID); v != "" {
			u, _ := uuid.Parse(v)
			a = &u
		}
		if t, err = s.repo.SetAssignee(ctx, id, a); err != nil {
			return httpx.Err[AdminDetailView](httpx.NewFailure(CodePersist).WithDiagnostic("assignee: " + err.Error()))
		}
	}
	d, err := s.adminDetail(ctx, t)
	if err != nil {
		return httpx.Err[AdminDetailView](httpx.NewFailure(CodePersist).WithDiagnostic("detail: " + err.Error()))
	}
	return httpx.Ok(d, CodeTicketUpdated)
}

func (s *service) AdminNote(ctx context.Context, who Admin, id uuid.UUID, in NoteInput) httpx.ServiceResult[AdminDetailView] {
	t, f := s.loadAdmin(ctx, id)
	if f != nil {
		return httpx.Err[AdminDetailView](*f)
	}
	body := strings.TrimSpace(in.Body)
	if n := utf8.RuneCountInString(body); n < 1 || n > 4000 {
		return httpx.Err[AdminDetailView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"body": "Write a note."}))
	}
	if _, err := s.repo.AddNote(ctx, db.CreateSupportNoteParams{TicketID: id, AdminID: pgUUID(who.ID), AdminName: who.Name, Body: body}); err != nil {
		return httpx.Err[AdminDetailView](httpx.NewFailure(CodePersist).WithDiagnostic("note: " + err.Error()))
	}
	d, err := s.adminDetail(ctx, t)
	if err != nil {
		return httpx.Err[AdminDetailView](httpx.NewFailure(CodePersist).WithDiagnostic("detail: " + err.Error()))
	}
	return httpx.Ok(d, CodeNoteAdded)
}

// firstName returns the leading word of a full name (for the email greeting). "" stays "".
func firstName(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.IndexByte(name, ' '); i > 0 {
		return name[:i]
	}
	return name
}
