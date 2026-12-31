package transactional

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// The asset filenames the templates may reference, that must exist in the hosted asset set
// (landing-page/public/email + mail-templates/assets). The checker asserts every image a rendered
// email points at is one of these known files, so a typo'd src never ships a broken image.
var knownAssets = map[string]bool{
	"servd-logo.png": true, "servd-mark.png": true,
	"illus-verify.png": true, "illus-welcome.png": true, "illus-invite.png": true,
	"illus-trial.png": true, "illus-lock.png": true, "illus-shield.png": true,
	"illus-menu.png": true, "illus-receipt.png": true, "illus-chart.png": true,
	"illus-card.png": true, "illus-calendar.png": true, "illus-started.png": true,
}

var imgSrc = regexp.MustCompile(`src="[^"]*?/([a-z0-9-]+\.png)"`)

// TestEveryImageIsKnown renders each template and checks every <img src> points at a known asset file.
// A rendered email that references an un-hosted image name fails here — before it reaches an inbox.
func TestEveryImageIsKnown(t *testing.T) {
	for _, name := range Names() {
		data := sample(name)
		r, err := Render(name, data)
		if err != nil {
			t.Fatalf("render %q: %v", name, err)
		}
		for _, m := range imgSrc.FindAllStringSubmatch(r.HTML, -1) {
			file := m[1]
			if !knownAssets[file] {
				t.Errorf("%q references unknown image %q (not in the hosted asset set)", name, file)
			}
		}
	}
}

// TestTemplateFilesPresent confirms the embed holds exactly the 21 html + 21 txt we expect.
func TestTemplateFilesPresent(t *testing.T) {
	var html, text int
	_ = fs.WalkDir(files, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		switch {
		case strings.HasSuffix(p, ".html"):
			html++
		case strings.HasSuffix(p, ".txt"):
			text++
		}
		return nil
	})
	if html != 21 {
		t.Errorf("expected 21 html templates, got %d", html)
	}
	if text != 21 {
		t.Errorf("expected 21 txt templates, got %d", text)
	}
}
