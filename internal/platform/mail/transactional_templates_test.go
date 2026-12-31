package mail

import (
	htmltpl "html/template"
	"strings"
	"testing"
	txttpl "text/template"
)

// The sprint 019 F4 transactional templates live in templates/transactional/ — embedded (via the
// package's //go:embed templates) but NOT parsed into the live mailer set (mail.go globs only
// templates/*.html). Each email ships an HTML document and a plain-text twin (<name>.txt). This test
// proves every HTML is a valid html/template, every .txt is a valid text/template, and each HTML has
// a matching .txt. It does not send or wire anything.
func TestTransactionalTemplatesParse(t *testing.T) {
	entries, err := files.ReadDir("templates/transactional")
	if err != nil {
		t.Fatalf("read transactional dir: %v", err)
	}
	html := map[string]bool{}
	text := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		b, err := files.ReadFile("templates/transactional/" + name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		switch {
		case strings.HasSuffix(name, ".html"):
			stem := strings.TrimSuffix(name, ".html")
			html[stem] = true
			if _, err := htmltpl.New(name).Parse(string(b)); err != nil {
				t.Fatalf("parse html %s: %v", name, err)
			}
		case strings.HasSuffix(name, ".txt"):
			stem := strings.TrimSuffix(name, ".txt")
			text[stem] = true
			if _, err := txttpl.New(name).Parse(string(b)); err != nil {
				t.Fatalf("parse txt %s: %v", name, err)
			}
		}
	}
	if len(html) != 17 {
		t.Fatalf("expected 17 HTML transactional templates, got %d", len(html))
	}
	// Every HTML email must have a plain-text twin with the same stem.
	for stem := range html {
		if !text[stem] {
			t.Errorf("missing plain-text twin for %s.html", stem)
		}
	}
}
