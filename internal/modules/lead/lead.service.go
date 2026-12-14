package lead

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/logging"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// service is the business logic (RFC §2d.i): typed input in, ServiceResult[T] out. It never
// sees *gin.Context and never returns a thrown domain error — a validation miss or a dedupe
// collision is a typed Failure in the result, not a panic.
type service struct {
	repo Repository
}

// NewService wires the service with its repo (constructor injection, RFC §9e).
func NewService(repo Repository) Service {
	return &service{repo: repo}
}

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

func (s *service) Create(ctx context.Context, in CreateLeadInput) httpx.ServiceResult[LeadView] {
	// --- validate (server is authoritative; never trust the client) ---
	fields := map[string]string{}
	in.Name = strings.TrimSpace(in.Name)
	in.Email = strings.TrimSpace(in.Email)
	in.Phone = strings.TrimSpace(in.Phone)
	in.Company = strings.TrimSpace(in.Company)
	in.Source = strings.TrimSpace(in.Source)

	if in.Name == "" {
		fields["name"] = "required"
	}
	// At least one contact method; email (if present) must look valid.
	if in.Email == "" && in.Phone == "" {
		fields["email"] = "email or phone required"
	}
	if in.Email != "" && !emailRe.MatchString(in.Email) {
		fields["email"] = "invalid"
	}
	if len(fields) > 0 {
		return httpx.Err[LeadView](httpx.NewFailure(CodeValidation).WithFields(fields))
	}

	// --- build the document ---
	now := time.Now().UTC()
	doc := leadDoc{
		ID:         primitive.NewObjectID().Hex(),
		Name:       in.Name,
		Email:      in.Email,
		EmailLower: strings.ToLower(in.Email),
		Phone:      in.Phone,
		Company:    in.Company,
		Message:    strings.TrimSpace(in.Message),
		Source:     orDefault(in.Source, "unknown"),
		Meta:       in.Meta,
		TraceID:    logging.TraceFrom(ctx),
		CreatedAt:  now,
	}

	// --- persist ---
	err := s.repo.Insert(ctx, doc)
	if err != nil {
		if errors.Is(err, ErrDuplicate) {
			// Soft outcome: already captured. Return the view without leaking that it's a dupe
			// as an error — the message key explains it; status is 200.
			return httpx.Ok(doc.toView(), CodeDuplicate)
		}
		return httpx.Err[LeadView](httpx.NewFailure(CodePersist).WithDiagnostic(err.Error()))
	}
	return httpx.Ok(doc.toView(), CodeCreated)
}

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
