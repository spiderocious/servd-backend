package table

import (
	"context"
	"regexp"
	"strings"

	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// The table link ("slug", note-2 #42) is the readable code printed under a table's QR and usable in
// place of its random code: `<guestBase>/m/<slug>`. It is the path of a shared public URL, so it is
// globally unique (case-insensitive), strictly shaped, and can never shadow a real QR code or one of
// the guest app's own paths.

// slugRE: 3–40 chars, lowercase letters/digits/hyphens, no leading/trailing hyphen.
var slugRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{1,38}[a-z0-9])$`)

// reservedSlugs are paths the guest app / landing site already own, plus words that would read as
// official. A slug equal to one of these is rejected.
var reservedSlugs = map[string]bool{
	"menu": true, "m": true, "t": true, "api": true, "admin": true, "owner": true, "kitchen": true,
	"waiter": true, "login": true, "signup": true, "sign-up": true, "cart": true, "checkout": true,
	"order": true, "orders": true, "pay": true, "payment": true, "scan": true, "entry": true,
	"servd": true, "help": true, "support": true, "app": true, "static": true, "assets": true,
}

// normalizeSlug lowercases + trims a candidate.
func normalizeSlug(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// slugProblem classifies a candidate WITHOUT touching the database: "" ok, "invalid" or "reserved".
func slugProblem(slug string) string {
	if !slugRE.MatchString(slug) || strings.Contains(slug, "--") {
		return "invalid"
	}
	if reservedSlugs[slug] {
		return "reserved"
	}
	return ""
}

// checkSlug is the full availability decision (shape, reserved words, another table's slug, a real QR
// code). reason is "" when the slug is free to use. excludeID lets a table keep its own slug.
func (s *service) checkSlug(ctx context.Context, slug string, excludeID uuid.UUID) (reason string, err error) {
	if p := slugProblem(slug); p != "" {
		return p, nil
	}
	if code, err := s.repo.TokenCodeTaken(ctx, slug); err != nil {
		return "", err
	} else if code {
		return "taken", nil
	}
	taken, err := s.repo.SlugTaken(ctx, slug, excludeID)
	if err != nil {
		return "", err
	}
	if taken {
		return "taken", nil
	}
	return "", nil
}

// CheckSlug answers "can this table link be used?" for the owner's live availability tick.
func (s *service) CheckSlug(ctx context.Context, slug string, excludeID *uuid.UUID) httpx.ServiceResult[SlugCheckView] {
	norm := normalizeSlug(slug)
	if norm == "" {
		return failFields[SlugCheckView](CodeValidation, map[string]string{"slug": "required"})
	}
	exclude := uuid.Nil
	if excludeID != nil {
		exclude = *excludeID
	}
	reason, err := s.checkSlug(ctx, norm, exclude)
	if err != nil {
		return persist[SlugCheckView]("check slug", err)
	}
	return httpx.Ok(SlugCheckView{Slug: norm, Available: reason == "", Reason: reason}, CodeSlugChecked)
}

// resolveSlugInput turns a request slug into the value to store: ok=false+failure when it can't be
// used. An empty/blank input means "no slug" (nil).
func (s *service) resolveSlugInput(ctx context.Context, raw string, excludeID uuid.UUID) (*string, *httpx.Failure) {
	norm := normalizeSlug(raw)
	if norm == "" {
		return nil, nil
	}
	reason, err := s.checkSlug(ctx, norm, excludeID)
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("check slug: " + err.Error())
		return nil, &f
	}
	switch reason {
	case "":
		return &norm, nil
	case "taken":
		f := httpx.NewFailure(CodeSlugTaken)
		return nil, &f
	default: // invalid | reserved
		f := httpx.NewFailure(CodeValidation).WithFields(map[string]string{"slug": slugReasonText(reason)})
		return nil, &f
	}
}

func slugReasonText(reason string) string {
	if reason == "reserved" {
		return "that link is reserved"
	}
	return "use 3–40 lowercase letters, numbers or hyphens"
}

var hexColourRE = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

// validateQRStyle checks an owner-supplied style and returns it normalised (colour upper-cased, text
// trimmed, empty CTA ⇒ default). Frame must be one of the known frames.
func validateQRStyle(in QRStyle) (QRStyle, map[string]string) {
	out := in
	fields := map[string]string{}
	out.Colour = strings.ToUpper(strings.TrimSpace(in.Colour))
	if !hexColourRE.MatchString(out.Colour) {
		fields["qrStyle.colour"] = "must be a #RRGGBB colour"
	}
	switch in.Frame {
	case FrameNone, FrameCard, FrameTent, FrameSticker:
	default:
		fields["qrStyle.frame"] = "must be none, card, tent or sticker"
	}
	out.Label = strings.TrimSpace(in.Label)
	if len([]rune(out.Label)) > 40 {
		fields["qrStyle.label"] = "at most 40 characters"
	}
	out.CTA = strings.TrimSpace(in.CTA)
	if out.CTA == "" {
		out.CTA = defaultQRCTA
	}
	if len([]rune(out.CTA)) > 40 {
		fields["qrStyle.cta"] = "at most 40 characters"
	}
	if len(fields) > 0 {
		return QRStyle{}, fields
	}
	return out, nil
}
