package access

import (
	"encoding/base64"
	"errors"

	"servd/backend/internal/cosmos/catalogue"
)

// Set is a permission set stored as a bitset over the catalogue's stable code numbers. A 417-permission
// catalogue is ~53 bytes, which is what rides in the access token (RFC section 6) instead of 417 strings.
type Set struct{ b []byte }

func bit(n int) (idx int, mask byte) { n--; return n / 8, 1 << (uint(n) % 8) }

// NewSet builds a set from permission keys; unknown keys are ignored.
func NewSet(perms ...catalogue.Perm) Set {
	s := Set{}
	for _, p := range perms {
		s.Add(p)
	}
	return s
}

// Add puts a permission in the set.
func (s *Set) Add(p catalogue.Perm) {
	cp, ok := catalogue.Get(p)
	if !ok {
		return
	}
	i, m := bit(cp.CodeNo)
	for len(s.b) <= i {
		s.b = append(s.b, 0)
	}
	s.b[i] |= m
}

// Remove takes a permission out of the set.
func (s *Set) Remove(p catalogue.Perm) {
	cp, ok := catalogue.Get(p)
	if !ok {
		return
	}
	i, m := bit(cp.CodeNo)
	if i < len(s.b) {
		s.b[i] &^= m
	}
}

// Has reports whether the set contains a permission.
func (s Set) Has(p catalogue.Perm) bool {
	cp, ok := catalogue.Get(p)
	if !ok {
		return false
	}
	i, m := bit(cp.CodeNo)
	return i < len(s.b) && s.b[i]&m != 0
}

// Perms lists the set's permissions in catalogue order.
func (s Set) Perms() []catalogue.Perm {
	var out []catalogue.Perm
	for _, p := range catalogue.All() {
		if s.Has(p.Key) {
			out = append(out, p.Key)
		}
	}
	return out
}

// Len is the number of permissions in the set.
func (s Set) Len() int { return len(s.Perms()) }

// Encode returns the compact token form (base64url of the bitset).
func (s Set) Encode() string { return base64.RawURLEncoding.EncodeToString(s.b) }

// Decode parses the token form. A set minted under an older, shorter catalogue decodes fine: bits beyond
// its length are simply absent.
func Decode(enc string) (Set, error) {
	b, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return Set{}, errors.New("access: bad permission bitset")
	}
	return Set{b: b}, nil
}

func (s Set) clone() Set { return Set{b: append([]byte(nil), s.b...)} }
