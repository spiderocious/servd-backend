package support

// CreateInput is POST /support/requests (public, signed-out OK) and POST /support/tickets (signed in).
type CreateInput struct {
	Name    string `json:"name"`
	Contact string `json:"contact"` // email or phone
	Topic   string `json:"topic"`
	Message string `json:"message"`
	// Context is the auto-attached error details line (code · url · browser · time). Optional.
	Context string `json:"context"`
	// Attachments are public upload URLs (screenshots), at most 3. Only signed-in apps can upload them.
	Attachments []string `json:"attachments"`
	// SourceApp is which app the request came from (owner | waiter | kitchen | guest | admin | accounts).
	SourceApp string `json:"sourceApp"`
}

// View is what the sender sees once the request is saved.
type View struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	// ID is the ticket id, present when the sender is signed in (so the app can open the thread).
	ID string `json:"id,omitempty"`
}

// Ticket statuses.
const (
	StatusOpen       = "open"
	StatusInProgress = "in_progress"
	StatusWaitingYou = "waiting_on_you"
	StatusResolved   = "resolved"
)

var statuses = map[string]bool{StatusOpen: true, StatusInProgress: true, StatusWaitingYou: true, StatusResolved: true}

// MessageView is one message in a ticket thread.
type MessageView struct {
	ID          string   `json:"id"`
	AuthorKind  string   `json:"authorKind"` // user | admin
	AuthorName  string   `json:"authorName"`
	Body        string   `json:"body"`
	Attachments []string `json:"attachments"`
	CreatedAt   string   `json:"createdAt"`
}

// TicketView is a ticket row in the user's own list.
type TicketView struct {
	ID            string `json:"id"`
	Ref           string `json:"ref"`
	Topic         string `json:"topic"`
	Subject       string `json:"subject"` // the first line of the opening message
	Status        string `json:"status"`
	Preview       string `json:"preview"` // the latest message
	LastAuthor    string `json:"lastAuthor"`
	Unread        bool   `json:"unread"`
	CreatedAt     string `json:"createdAt"`
	LastMessageAt string `json:"lastMessageAt"`
}

// ThreadView is one ticket with its messages (the user's view — no internal notes).
type ThreadView struct {
	Ticket   TicketView    `json:"ticket"`
	Messages []MessageView `json:"messages"`
}

// ReplyInput is a message added to a thread (by the user or the team).
type ReplyInput struct {
	Body        string   `json:"body"`
	Attachments []string `json:"attachments"`
}

// UnreadView is the badge count.
type UnreadView struct {
	Count int64 `json:"count"`
}

// Prefill is what the create form starts with for a signed-in user.
type PrefillView struct {
	Name    string `json:"name"`
	Contact string `json:"contact"`
}

// ---- team (admin) side ----

// AdminTicketView is a ticket row in the team inbox.
type AdminTicketView struct {
	TicketView
	Name         string `json:"name"`
	Contact      string `json:"contact"`
	SourceApp    string `json:"sourceApp"`
	BusinessID   string `json:"businessId,omitempty"`
	AssigneeID   string `json:"assigneeId,omitempty"`
	AssigneeName string `json:"assigneeName,omitempty"`
}

// NoteView is an internal team note.
type NoteView struct {
	ID        string `json:"id"`
	AdminName string `json:"adminName"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt"`
}

// AdminListView is the team inbox page: rows + per-status counts.
type AdminListView struct {
	Tickets []AdminTicketView `json:"tickets"`
	Counts  map[string]int64  `json:"counts"`
}

// AdminDetailView is a ticket as the team sees it: thread, internal notes and the sender's context.
type AdminDetailView struct {
	Ticket   AdminTicketView `json:"ticket"`
	Context  string          `json:"context"`
	Messages []MessageView   `json:"messages"`
	Notes    []NoteView      `json:"notes"`
}

// UpdateInput changes a ticket's status and/or assignee (admin).
type UpdateInput struct {
	Status *string `json:"status"`
	// AssigneeID: a uuid assigns, "" unassigns, absent leaves it.
	AssigneeID *string `json:"assigneeId"`
}

// NoteInput is an internal note body.
type NoteInput struct {
	Body string `json:"body"`
}

// topics is the allow-list behind the "What's it about?" select.
var topics = map[string]bool{
	"page_wont_load": true, "payment_problem": true, "order_problem": true,
	"account_access": true, "billing": true, "something_else": true,
}

var topicLabels = map[string]string{
	"page_wont_load": "A page won’t load", "payment_problem": "A payment problem", "order_problem": "An order problem",
	"account_access": "Account access", "billing": "Billing", "something_else": "Something else",
}

var sourceApps = map[string]bool{"owner": true, "waiter": true, "kitchen": true, "guest": true, "admin": true, "accounts": true}
