package support

import (
	"context"
	"log/slog"
	"testing"

	db "servd/backend/internal/db/gen"
)

type fakeRepo struct{ got db.CreateSupportRequestParams }

func (f *fakeRepo) Create(ctx context.Context, p db.CreateSupportRequestParams) (db.SupportRequest, error) {
	f.got = p
	return db.SupportRequest{Ref: "SV-2481", Name: p.Name, Topic: p.Topic, SourceApp: p.SourceApp}, nil
}

func valid() CreateInput {
	return CreateInput{Name: "Tolu Bakare", Contact: "0803 555 0192", Topic: "page_wont_load",
		Message: "I scanned the QR on Table 4 and got a page not found screen.", SourceApp: "guest"}
}

func TestCreate_Valid(t *testing.T) {
	r := &fakeRepo{}
	res := NewService(r, slog.Default()).Create(context.Background(), valid())
	if !res.IsOk() || res.Value().Ref != "SV-2481" {
		t.Fatalf("want ok with ref, got %+v", res)
	}
	if r.got.Attachments != "[]" {
		t.Fatalf("nil attachments must store as [], got %s", r.got.Attachments)
	}
}

func TestCreate_Validation(t *testing.T) {
	cases := map[string]func(*CreateInput){
		"no name":       func(i *CreateInput) { i.Name = " " },
		"short msg":     func(i *CreateInput) { i.Message = "help" },
		"bad topic":     func(i *CreateInput) { i.Topic = "nope" },
		"4 attachments": func(i *CreateInput) { i.Attachments = []string{"https://a", "https://b", "https://c", "https://d"} },
		"bad url":       func(i *CreateInput) { i.Attachments = []string{"javascript:alert(1)"} },
	}
	for name, mut := range cases {
		in := valid()
		mut(&in)
		res := NewService(&fakeRepo{}, slog.Default()).Create(context.Background(), in)
		if res.IsOk() || res.Failure().Code.Identity != CodeValidation.Identity {
			t.Fatalf("%s: want validation failure, got %+v", name, res)
		}
	}
}
