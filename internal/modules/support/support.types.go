package support

// CreateInput is POST /support/requests. Public: the sender may be signed out (guest 404, accounts).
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
}

// topics is the allow-list behind the "What's it about?" select.
var topics = map[string]bool{
	"page_wont_load": true, "payment_problem": true, "order_problem": true,
	"account_access": true, "billing": true, "something_else": true,
}

var sourceApps = map[string]bool{"owner": true, "waiter": true, "kitchen": true, "guest": true, "admin": true, "accounts": true}
