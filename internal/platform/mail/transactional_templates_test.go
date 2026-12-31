package mail

import (
	htmltpl "html/template"
	"testing"
)

// The sprint 019 F4 transactional templates live in templates/transactional/ — embedded (via the
// package's //go:embed templates) but NOT parsed into the live mailer set (mail.go globs only
// templates/*.html). This test proves they are all still valid html/template documents, so when they
// are wired later they parse cleanly. It does not send or wire anything.
func TestTransactionalTemplatesParse(t *testing.T) {
	entries, err := files.ReadDir("templates/transactional")
	if err != nil {
		t.Fatalf("read transactional dir: %v", err)
	}
	var htmlCount int
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || len(name) < 5 || name[len(name)-5:] != ".html" {
			continue
		}
		htmlCount++
		b, err := files.ReadFile("templates/transactional/" + name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if _, err := htmltpl.New(name).Parse(string(b)); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
	}
	if htmlCount == 0 {
		t.Fatal("expected at least one transactional template")
	}
}
