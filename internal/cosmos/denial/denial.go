// Package denial turns a refused permission into a coded, traceable response (sprint 022 RFC section 8).
// Every catalogue permission has its OWN code, SV-PERM-ERR-nnnn, where nnnn is the permission's stable
// catalogue number, so given a code in a log or a screenshot you know exactly which permission was missing.
package denial

import (
	"fmt"
	"net/http"
	"strings"

	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/messages"
)

var byPerm = map[catalogue.Perm]codes.Code{}

func init() {
	for _, p := range catalogue.All() {
		key := "perm." + string(p.Key)
		c := codes.New(fmt.Sprintf("SV-PERM-ERR-%04d", p.CodeNo), key, codes.SevForbidden, http.StatusForbidden)
		byPerm[p.Key] = c
		messages.Register(messages.DefaultLocale, key, Message(p))
	}
}

// Code returns the denial code for a permission.
func Code(p catalogue.Perm) codes.Code { return byPerm[p] }

// Message is the sentence a person sees when refused, written from the permission's label.
func Message(p catalogue.Permission) string {
	l := strings.TrimSpace(p.Label)
	if l == "" {
		return "You don't have access to this."
	}
	l = strings.ToLower(l[:1]) + l[1:]
	return "You don't have permission to " + strings.TrimSuffix(l, ".") + ". Ask the restaurant owner or manager."
}

// RequiredMessageKeys lists every message key the module registers, for the startup check
// (messages.MustHave), as the other modules do.
func RequiredMessageKeys() []string {
	out := make([]string, 0, len(byPerm))
	for _, p := range catalogue.All() {
		out = append(out, "perm."+string(p.Key))
	}
	return out
}
