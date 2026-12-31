package denial

import (
	"strings"
	"testing"

	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/platform/messages"
)

func TestEveryPermissionHasItsOwnCode(t *testing.T) {
	seen := map[string]catalogue.Perm{}
	for _, p := range catalogue.All() {
		c := Code(p.Key)
		if c.Identity == "" {
			t.Fatalf("%s has no denial code", p.Key)
		}
		if other, dup := seen[c.Identity]; dup {
			t.Fatalf("code %s shared by %s and %s", c.Identity, other, p.Key)
		}
		seen[c.Identity] = p.Key
		if c.HTTPStatus != 403 {
			t.Errorf("%s: status %d, want 403", p.Key, c.HTTPStatus)
		}
	}
}

func TestCodeNumberMatchesTheCatalogueNumber(t *testing.T) {
	p := catalogue.MustGet(catalogue.PermOrderCancel)
	want := "SV-PERM-ERR-" + pad4(p.CodeNo)
	if got := Code(catalogue.PermOrderCancel).Identity; got != want {
		t.Fatalf("order.cancel code = %s, want %s", got, want)
	}
}

func TestMessagesAreRegisteredAndReadable(t *testing.T) {
	if err := messages.MustHave(RequiredMessageKeys()...); err != nil {
		t.Fatalf("messages missing: %v", err)
	}
	m := messages.Get(messages.DefaultLocale, "perm.order.cancel")
	if !strings.Contains(m, "cancel") || !strings.HasPrefix(m, "You don't have permission to ") {
		t.Fatalf("unexpected message %q", m)
	}
}

func pad4(n int) string {
	s := "0000" + itoa(n)
	return s[len(s)-4:]
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	b := []byte{}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
