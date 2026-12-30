package support

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"unicode/utf8"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"
)

// Repository is the Postgres seam.
type Repository interface {
	Create(ctx context.Context, p db.CreateSupportRequestParams) (db.SupportRequest, error)
}

// Service validates and stores a support request.
type Service interface {
	Create(ctx context.Context, in CreateInput) httpx.ServiceResult[View]
}

type service struct {
	repo Repository
	log  *slog.Logger
}

func NewService(repo Repository, log *slog.Logger) Service { return &service{repo: repo, log: log} }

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
	if len(in.Attachments) > 3 {
		f["attachments"] = "You can add up to 3 screenshots."
	}
	for _, a := range in.Attachments {
		if !strings.HasPrefix(a, "https://") && !strings.HasPrefix(a, "http://") {
			f["attachments"] = "That attachment isn’t valid."
		}
	}
	return f
}

func (s *service) Create(ctx context.Context, in CreateInput) httpx.ServiceResult[View] {
	if f := validate(in); len(f) > 0 {
		return httpx.Err[View](httpx.NewFailure(CodeValidation).WithFields(f))
	}
	atts := in.Attachments
	if atts == nil {
		atts = []string{}
	}
	attJSON, _ := json.Marshal(atts)
	src := in.SourceApp
	if !sourceApps[src] {
		src = ""
	}
	ctxLine := strings.TrimSpace(in.Context)
	if utf8.RuneCountInString(ctxLine) > 500 {
		ctxLine = string([]rune(ctxLine)[:500])
	}
	row, err := s.repo.Create(ctx, db.CreateSupportRequestParams{
		Name: strings.TrimSpace(in.Name), Contact: strings.TrimSpace(in.Contact), Topic: in.Topic,
		Message: strings.TrimSpace(in.Message), Context: ctxLine, Attachments: string(attJSON), SourceApp: src,
	})
	if err != nil {
		return httpx.Err[View](httpx.NewFailure(CodePersist).WithDiagnostic("create support request: " + err.Error()))
	}
	s.log.Info("support request received", "ref", row.Ref, "topic", row.Topic, "source", row.SourceApp)
	return httpx.Ok(View{Ref: row.Ref, Name: row.Name}, CodeReceived)
}
