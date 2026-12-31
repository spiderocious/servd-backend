package support

import (
	"context"
	"io"
	"log/slog"
	"sort"
	"strings"
	"testing"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

var testLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// ---- in-memory fakes ----

type fakeRepo struct {
	tickets  map[uuid.UUID]db.SupportRequest
	messages []db.SupportMessage
	notes    []db.SupportNote
	users    map[uuid.UUID][2]string // name, email
	seq      int
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{tickets: map[uuid.UUID]db.SupportRequest{}, users: map[uuid.UUID][2]string{}}
}

func (f *fakeRepo) Create(_ context.Context, p db.CreateSupportRequestParams) (db.SupportRequest, error) {
	f.seq++
	now := time.Now()
	t := db.SupportRequest{ID: uuid.New(), Ref: "SV-" + string(rune('0'+f.seq)), Name: p.Name, Contact: p.Contact, Topic: p.Topic, Message: p.Message,
		Context: p.Context, Attachments: p.Attachments, SourceApp: p.SourceApp, BusinessID: p.BusinessID, UserID: p.UserID, Status: StatusOpen,
		CreatedAt: now, LastMessageAt: now, UserLastReadAt: now}
	f.tickets[t.ID] = t
	return t, nil
}
func (f *fakeRepo) AddMessage(_ context.Context, p db.CreateSupportMessageParams) (db.SupportMessage, error) {
	m := db.SupportMessage{ID: uuid.New(), TicketID: p.TicketID, AuthorKind: p.AuthorKind, AuthorID: p.AuthorID, AuthorName: p.AuthorName, Body: p.Body,
		Attachments: p.Attachments, CreatedAt: time.Now().Add(time.Duration(len(f.messages)) * time.Millisecond)}
	f.messages = append(f.messages, m)
	return m, nil
}
func (f *fakeRepo) Messages(_ context.Context, id uuid.UUID) ([]db.SupportMessage, error) {
	var out []db.SupportMessage
	for _, m := range f.messages {
		if m.TicketID == id {
			out = append(out, m)
		}
	}
	return out, nil
}
func (f *fakeRepo) Touch(_ context.Context, id uuid.UUID, status *string) (db.SupportRequest, error) {
	t := f.tickets[id]
	t.LastMessageAt = time.Now()
	if status != nil {
		t.Status = *status
	}
	f.tickets[id] = t
	return t, nil
}
func (f *fakeRepo) SetStatus(_ context.Context, id uuid.UUID, status string) (db.SupportRequest, error) {
	t := f.tickets[id]
	t.Status = status
	f.tickets[id] = t
	return t, nil
}
func (f *fakeRepo) SetAssignee(_ context.Context, id uuid.UUID, a *uuid.UUID) (db.SupportRequest, error) {
	t := f.tickets[id]
	t.AssigneeID = pgtype.UUID{}
	if a != nil {
		t.AssigneeID = pgUUID(*a)
	}
	f.tickets[id] = t
	return t, nil
}
func (f *fakeRepo) Get(_ context.Context, id uuid.UUID) (db.SupportRequest, bool, error) {
	t, ok := f.tickets[id]
	return t, ok, nil
}
func (f *fakeRepo) GetForUser(_ context.Context, id, user uuid.UUID) (db.SupportRequest, bool, error) {
	t, ok := f.tickets[id]
	if !ok || !t.UserID.Valid || uuid.UUID(t.UserID.Bytes) != user {
		return db.SupportRequest{}, false, nil
	}
	return t, true, nil
}
func (f *fakeRepo) ListForUser(ctx context.Context, user uuid.UUID) ([]db.ListUserSupportTicketsRow, error) {
	var out []db.ListUserSupportTicketsRow
	for _, t := range f.tickets {
		if !t.UserID.Valid || uuid.UUID(t.UserID.Bytes) != user {
			continue
		}
		msgs, _ := f.Messages(ctx, t.ID)
		unread := false
		for _, m := range msgs {
			if m.AuthorKind == "admin" && m.CreatedAt.After(t.UserLastReadAt) {
				unread = true
			}
		}
		out = append(out, db.ListUserSupportTicketsRow{ID: t.ID, Ref: t.Ref, Topic: t.Topic, Message: t.Message, Status: t.Status,
			CreatedAt: t.CreatedAt, LastMessageAt: t.LastMessageAt, Unread: unread})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out, nil
}
func (f *fakeRepo) MarkRead(_ context.Context, id, user uuid.UUID) error {
	t := f.tickets[id]
	t.UserLastReadAt = time.Now().Add(time.Hour) // anything after the existing messages
	f.tickets[id] = t
	return nil
}
func (f *fakeRepo) UnreadCount(ctx context.Context, user uuid.UUID) (int64, error) {
	rows, _ := f.ListForUser(ctx, user)
	var n int64
	for _, r := range rows {
		if r.Unread {
			n++
		}
	}
	return n, nil
}
func (f *fakeRepo) ListAdmin(_ context.Context, p db.ListSupportTicketsAdminParams) ([]db.ListSupportTicketsAdminRow, error) {
	var out []db.ListSupportTicketsAdminRow
	for _, t := range f.tickets {
		if p.Status != nil && t.Status != *p.Status {
			continue
		}
		if p.Search != nil && !strings.Contains(strings.ToLower(t.Message+t.Name+t.Ref), strings.ToLower(*p.Search)) {
			continue
		}
		out = append(out, db.ListSupportTicketsAdminRow{ID: t.ID, Ref: t.Ref, Name: t.Name, Contact: t.Contact, Topic: t.Topic, Message: t.Message, Status: t.Status})
	}
	return out, nil
}
func (f *fakeRepo) StatusCounts(context.Context) (map[string]int64, error) {
	out := map[string]int64{}
	for _, t := range f.tickets {
		out[t.Status]++
	}
	return out, nil
}
func (f *fakeRepo) AddNote(_ context.Context, p db.CreateSupportNoteParams) (db.SupportNote, error) {
	n := db.SupportNote{ID: uuid.New(), TicketID: p.TicketID, AdminName: p.AdminName, Body: p.Body, CreatedAt: time.Now()}
	f.notes = append(f.notes, n)
	return n, nil
}
func (f *fakeRepo) Notes(_ context.Context, id uuid.UUID) ([]db.SupportNote, error) {
	var out []db.SupportNote
	for _, n := range f.notes {
		if n.TicketID == id {
			out = append(out, n)
		}
	}
	return out, nil
}
func (f *fakeRepo) UserContact(_ context.Context, id uuid.UUID) (string, string, error) {
	u := f.users[id]
	return u[0], u[1], nil
}

type fakeMail struct {
	sent []struct {
		to      []string
		subject string
	}
}

func (m *fakeMail) Send(_ context.Context, to []string, subject, _ string) {
	m.sent = append(m.sent, struct {
		to      []string
		subject string
	}{to, subject})
}

// SendDesigned records the send keyed by template kind so assertions can tell ack/reply apart.
func (m *fakeMail) SendDesigned(_ context.Context, to []string, kind string, _ any) {
	m.sent = append(m.sent, struct {
		to      []string
		subject string
	}{to, kind})
}

type fakeNotify struct{ kinds []string }

func (n *fakeNotify) Notify(_ context.Context, _ uuid.UUID, kind string, _ any) error {
	n.kinds = append(n.kinds, kind)
	return nil
}

func valid() CreateInput {
	return CreateInput{Name: "Ada Obi", Contact: "ada@example.com", Topic: "page_wont_load", Message: "The dashboard will not load for me today.", SourceApp: "owner"}
}

func newSvc(r *fakeRepo) (*service, *fakeMail, *fakeNotify) {
	m, n := &fakeMail{}, &fakeNotify{}
	return NewService(r, testLog).WithMail(m, []string{"team@getservd.io"}, "https://owner.getservd.io").WithNotifier(n), m, n
}

func assertFail[T any](t *testing.T, r httpx.ServiceResult[T], want string) {
	t.Helper()
	if r.IsOk() {
		t.Fatalf("expected failure %s, got ok", want)
	}
	if got := r.Failure().Code.Identity; got != want {
		t.Fatalf("code = %s, want %s", got, want)
	}
}

// ---- tests ----

func TestCreate_ValidatesAndEmailsTeamAndSender(t *testing.T) {
	r := newFakeRepo()
	svc, mail, _ := newSvc(r)
	bad := valid()
	bad.Message = "short"
	assertFail(t, svc.Create(context.Background(), Sender{}, bad), CodeValidation.Identity)

	res := svc.Create(context.Background(), Sender{}, valid())
	if !res.IsOk() || res.Value().Ref == "" || res.Value().ID != "" {
		t.Fatalf("a signed-out request is saved with a ref and no ticket id, got %+v", res.Value())
	}
	if len(mail.sent) != 2 || mail.sent[0].to[0] != "team@getservd.io" || mail.sent[1].to[0] != "ada@example.com" {
		t.Fatalf("want a team email then a sender confirmation, got %+v", mail.sent)
	}
	phone := valid()
	phone.Contact = "08031234567"
	mail.sent = nil
	svc.Create(context.Background(), Sender{}, phone)
	if len(mail.sent) != 1 {
		t.Fatalf("a phone contact gets no confirmation email, got %d emails", len(mail.sent))
	}
}

func TestTickets_AreTheUsersOwn_OtherUsersGetNotFound(t *testing.T) {
	r := newFakeRepo()
	svc, _, _ := newSvc(r)
	alice, bob, biz := uuid.New(), uuid.New(), uuid.New()
	a := Sender{UserID: alice, BusinessID: biz}
	res := svc.Create(context.Background(), a, valid())
	id, _ := uuid.Parse(res.Value().ID)
	if mine := svc.MyTickets(context.Background(), a); len(mine.Value()) != 1 {
		t.Fatalf("alice should see her ticket")
	}
	if theirs := svc.MyTickets(context.Background(), Sender{UserID: bob, BusinessID: biz}); len(theirs.Value()) != 0 {
		t.Fatalf("bob must not see alice's ticket")
	}
	assertFail(t, svc.MyThread(context.Background(), Sender{UserID: bob, BusinessID: biz}, id), CodeTicketNotFound.Identity)
	assertFail(t, svc.MyReply(context.Background(), Sender{UserID: bob}, id, ReplyInput{Body: "hi"}), CodeTicketNotFound.Identity)
}

func TestThread_TeamReplyUnreadResolveReopenAndNotes(t *testing.T) {
	r := newFakeRepo()
	svc, mail, notify := newSvc(r)
	user, biz := uuid.New(), uuid.New()
	r.users[user] = [2]string{"Ada Obi", "ada@example.com"}
	me := Sender{UserID: user, BusinessID: biz}
	id, _ := uuid.Parse(svc.Create(context.Background(), me, valid()).Value().ID)

	// The team replies: status → waiting on you, sender emailed, badge raised, unread = 1.
	admin := Admin{ID: uuid.New(), Name: "Tola"}
	mail.sent = nil
	rep := svc.AdminReply(context.Background(), admin, id, ReplyInput{Body: "Try clearing your cache."})
	if !rep.IsOk() || rep.Value().Ticket.Status != StatusWaitingYou {
		t.Fatalf("a team reply moves the ticket to waiting_on_you, got %+v", rep.Value().Ticket.Status)
	}
	if len(mail.sent) != 1 || mail.sent[0].to[0] != "ada@example.com" {
		t.Fatalf("the sender should be emailed the reply, got %+v", mail.sent)
	}
	if len(notify.kinds) != 1 || notify.kinds[0] != "support.ticket.reply" {
		t.Fatalf("the live badge event should fire, got %v", notify.kinds)
	}
	if n := svc.MyUnread(context.Background(), me).Value().Count; n != 1 {
		t.Fatalf("unread = %d, want 1", n)
	}
	// Opening the thread clears the badge; internal notes never appear in the user's view.
	svc.AdminNote(context.Background(), admin, id, NoteInput{Body: "Looks like the CDN."})
	th := svc.MyThread(context.Background(), me, id)
	if len(th.Value().Messages) != 2 {
		t.Fatalf("thread = opening message + team reply, got %d", len(th.Value().Messages))
	}
	if n := svc.MyUnread(context.Background(), me).Value().Count; n != 0 {
		t.Fatalf("opening the thread should clear unread, got %d", n)
	}
	if d := svc.AdminDetail(context.Background(), id); len(d.Value().Notes) != 1 {
		t.Fatalf("the team sees the internal note")
	}
	// The user replies (back to open), resolves, then reopens.
	if rr := svc.MyReply(context.Background(), me, id, ReplyInput{Body: "Still broken."}); rr.Value().Ticket.Status != StatusOpen {
		t.Fatalf("a user reply puts the ticket back to open")
	}
	if res := svc.MyResolve(context.Background(), me, id, true); res.Value().Ticket.Status != StatusResolved {
		t.Fatalf("the user can resolve their own ticket")
	}
	if res := svc.MyResolve(context.Background(), me, id, false); res.Value().Ticket.Status != StatusOpen {
		t.Fatalf("…and reopen it")
	}
}

func TestAdmin_ListFiltersAndUpdate(t *testing.T) {
	r := newFakeRepo()
	svc, _, _ := newSvc(r)
	svc.Create(context.Background(), Sender{}, valid())
	two := valid()
	two.Name, two.Message = "Bola", "My payout has not arrived since Monday."
	svc.Create(context.Background(), Sender{}, two)
	if l := svc.AdminList(context.Background(), "", "", "payout", 1); len(l.Value().Tickets) != 1 || l.Value().Tickets[0].Name != "Bola" {
		t.Fatalf("search should find Bola's ticket, got %+v", l.Value().Tickets)
	}
	id, _ := uuid.Parse(svc.AdminList(context.Background(), "", "", "", 1).Value().Tickets[0].ID)
	bad := "exploded"
	assertFail(t, svc.AdminUpdate(context.Background(), id, UpdateInput{Status: &bad}), CodeBadStatus.Identity)
	prog := StatusInProgress
	if u := svc.AdminUpdate(context.Background(), id, UpdateInput{Status: &prog}); u.Value().Ticket.Status != StatusInProgress {
		t.Fatalf("status should update")
	}
	if l := svc.AdminList(context.Background(), StatusInProgress, "", "", 1); len(l.Value().Tickets) != 1 || l.Value().Counts[StatusInProgress] != 1 {
		t.Fatalf("filter by status + counts, got %+v", l.Value())
	}
}
