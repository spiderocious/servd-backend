package lead

import "time"

// Wire + row types for the lead module (RFC §2d-bis: types.go holds wire types, row types,
// and the mappers between them). This is a reasonable default schema for a "submit a lead"
// endpoint; when the exact payload is supplied, this file + the validation in the service are
// the localized place that changes — nothing else in the module or platform moves.

// CreateLeadInput is the parsed, validated request body (the wire IN type). Pointers/omitempty
// are avoided here; the service validates required fields and returns CodeValidation on failure.
type CreateLeadInput struct {
	Name    string            `json:"name"`
	Email   string            `json:"email"`
	Phone   string            `json:"phone"`
	Company string            `json:"company"`
	Message string            `json:"message"`
	Source  string            `json:"source"`           // e.g. "landing-page"
	Meta    map[string]string `json:"meta,omitempty"`   // free-form extra fields
}

// LeadView is the wire OUT type returned to the client (no internal-only fields).
type LeadView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	Phone     string    `json:"phone"`
	Company   string    `json:"company"`
	Source    string    `json:"source"`
	CreatedAt time.Time `json:"createdAt"`
}

// leadDoc is the Mongo document (the row type). Kept separate from the wire types so storage
// shape and API shape evolve independently (RFC mapper discipline).
type leadDoc struct {
	ID         string            `bson:"_id"`
	Name       string            `bson:"name"`
	Email      string            `bson:"email"`
	EmailLower string            `bson:"email_lower"` // for dedupe / case-insensitive lookups
	Phone      string            `bson:"phone"`
	Company    string            `bson:"company"`
	Message    string            `bson:"message"`
	Source     string            `bson:"source"`
	Meta       map[string]string `bson:"meta,omitempty"`
	TraceID    string            `bson:"trace_id"` // the request that created it (RFC §4d traceability)
	CreatedAt  time.Time         `bson:"created_at"`
}

// toView maps a stored document to the wire OUT type (RFC: dates serialise as ISO via JSON).
func (d leadDoc) toView() LeadView {
	return LeadView{
		ID:        d.ID,
		Name:      d.Name,
		Email:     d.Email,
		Phone:     d.Phone,
		Company:   d.Company,
		Source:    d.Source,
		CreatedAt: d.CreatedAt,
	}
}
