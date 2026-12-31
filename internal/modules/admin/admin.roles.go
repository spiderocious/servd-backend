package admin

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"servd/backend/internal/cosmos/access"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/cosmos/templates"
	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"
)

// Operator roles are data, editable like restaurant roles (sprint 022 D22-26): the four built-in roles are
// seeded from the platform templates, a super admin can edit them (with Reset to default) and create more.
var (
	CodeRoleList   = codes.New("SV-ADMIN-OK-0060", "admin.role_list", codes.SevOK, http.StatusOK)
	CodeRoleSaved  = codes.New("SV-ADMIN-OK-0061", "admin.role_saved", codes.SevOK, http.StatusOK)
	CodeRoleExists = codes.New("SV-ADMIN-ERR-0007", "admin.role_exists", codes.SevConflict, http.StatusConflict)
	CodeRoleLocked = codes.New("SV-ADMIN-ERR-0008", "admin.role_locked", codes.SevBusinessRule, http.StatusConflict)
	CodeRoleInUse  = codes.New("SV-ADMIN-ERR-0009", "admin.role_in_use", codes.SevConflict, http.StatusConflict)
)

func init() {
	for k, v := range map[string]string{
		"admin.role_list":   "OK",
		"admin.role_saved":  "Role saved.",
		"admin.role_exists": "There is already a role with that name.",
		"admin.role_locked": "The Super admin role always keeps full access, so it can't be changed.",
		"admin.role_in_use": "That role is in use.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

// OperatorRoleView is one operator role on the wire.
type OperatorRoleView struct {
	Key         string   `json:"key"`
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
	Builtin     bool     `json:"builtin"`
}

// OperatorRoleInput creates or edits an operator role. Actor is set by the controller from the token.
type OperatorRoleInput struct {
	Name        string     `json:"name"`
	Permissions []string   `json:"permissions"`
	Actor       *Principal `json:"-"`
}

func toRoleView(r db.OperatorRole) OperatorRoleView {
	return OperatorRoleView{Key: r.Key, Name: r.Name, Permissions: r.Permissions, Builtin: r.Builtin}
}

func slugKey(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "_"):
			b.WriteRune('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

// operatorGrantable keeps only catalogue permissions an operator role may contain.
func operatorGrantable(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, k := range in {
		cp, ok := catalogue.Get(catalogue.Perm(k))
		if !ok || !cp.Grantable || cp.Domain != "admin" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// rolePerms is what a role key holds: the stored role if present, else its built-in template.
func (s *service) rolePerms(ctx context.Context, key string) ([]catalogue.Perm, bool) {
	if r, ok, err := s.repo.GetOperatorRole(ctx, key); err == nil && ok {
		return toPerms(r.Permissions), true
	}
	if t, ok := templates.Platform(key); ok {
		return t.Permissions, true
	}
	return nil, false
}

func toPerms(in []string) []catalogue.Perm {
	out := make([]catalogue.Perm, 0, len(in))
	for _, k := range in {
		out = append(out, catalogue.Perm(k))
	}
	return out
}

// principalSet is what the caller holds: the decoded set when present, else their role's current set.
func (s *service) principalSet(ctx context.Context, p Principal) access.Set {
	if p.Set.Len() > 0 {
		return p.Set
	}
	perms, _ := s.rolePerms(ctx, p.Role)
	return access.Resolve(access.Assignment{Roles: [][]catalogue.Perm{perms}}, access.ResolveOpts{})
}

// canGrantRole is the no-escalation rule: a role may only be handed out by someone holding all of it.
func (s *service) canGrantRole(ctx context.Context, p Principal, role string) bool {
	perms, ok := s.rolePerms(ctx, role)
	return ok && access.CanGrant(s.principalSet(ctx, p), perms...)
}

func (s *service) roleExists(ctx context.Context, key string) bool {
	_, ok := s.rolePerms(ctx, key)
	return ok
}

// EnsureOperatorRoles seeds the built-in operator roles from the templates (idempotent: it never overwrites
// an edited role; "Reset to default" does that on purpose).
func (s *service) EnsureOperatorRoles(ctx context.Context) error {
	for _, t := range templates.PlatformSet() {
		if err := s.repo.InsertOperatorRoleIfMissing(ctx, t.Key, t.Name, templates.Strings(t.Permissions), templates.Version()); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) ListRoles(ctx context.Context) httpx.ServiceResult[[]OperatorRoleView] {
	rows, err := s.repo.ListOperatorRoles(ctx)
	if err != nil {
		return failDiag[[]OperatorRoleView](CodePersist, "list roles: "+err.Error())
	}
	out := make([]OperatorRoleView, 0, len(rows))
	for _, r := range rows {
		out = append(out, toRoleView(r))
	}
	return httpx.Ok(out, CodeRoleList)
}

func (s *service) CreateRole(ctx context.Context, in OperatorRoleInput) httpx.ServiceResult[OperatorRoleView] {
	name := strings.TrimSpace(in.Name)
	key := slugKey(name)
	if key == "" {
		return fail[OperatorRoleView](CodeValidation)
	}
	if s.roleExists(ctx, key) {
		return fail[OperatorRoleView](CodeRoleExists)
	}
	perms := operatorGrantable(in.Permissions)
	if in.Actor != nil && !access.CanGrant(s.principalSet(ctx, *in.Actor), toPerms(perms)...) {
		return fail[OperatorRoleView](CodeCannotGrant)
	}
	row, err := s.repo.UpsertOperatorRole(ctx, db.UpsertOperatorRoleParams{Key: key, Name: name, Permissions: perms, Builtin: false})
	if err != nil {
		return failDiag[OperatorRoleView](CodePersist, "create role: "+err.Error())
	}
	return httpx.Ok(toRoleView(row), CodeRoleSaved)
}

func (s *service) UpdateRole(ctx context.Context, key string, in OperatorRoleInput) httpx.ServiceResult[OperatorRoleView] {
	cur, ok, err := s.repo.GetOperatorRole(ctx, key)
	if err != nil {
		return failDiag[OperatorRoleView](CodePersist, "get role: "+err.Error())
	}
	if !ok {
		return fail[OperatorRoleView](CodeBadRole)
	}
	if key == "super_admin" { // the recovery role always keeps everything
		return fail[OperatorRoleView](CodeRoleLocked)
	}
	perms := operatorGrantable(in.Permissions)
	if in.Actor != nil && !access.CanGrant(s.principalSet(ctx, *in.Actor), toPerms(perms)...) {
		return fail[OperatorRoleView](CodeCannotGrant)
	}
	name := cur.Name
	if n := strings.TrimSpace(in.Name); n != "" {
		name = n
	}
	row, err := s.repo.UpsertOperatorRole(ctx, db.UpsertOperatorRoleParams{Key: key, Name: name, Permissions: perms, Builtin: cur.Builtin, TemplateVersion: cur.TemplateVersion})
	if err != nil {
		return failDiag[OperatorRoleView](CodePersist, "update role: "+err.Error())
	}
	return httpx.Ok(toRoleView(row), CodeRoleSaved)
}

func (s *service) ResetRole(ctx context.Context, key string, actor *Principal) httpx.ServiceResult[OperatorRoleView] {
	t, ok := templates.Platform(key)
	cur, found, err := s.repo.GetOperatorRole(ctx, key)
	if err != nil || !found || !ok || !cur.Builtin {
		return fail[OperatorRoleView](CodeBadRole)
	}
	if key == "super_admin" {
		return fail[OperatorRoleView](CodeRoleLocked)
	}
	if actor != nil && !access.CanGrant(s.principalSet(ctx, *actor), t.Permissions...) {
		return fail[OperatorRoleView](CodeCannotGrant)
	}
	v := int32(templates.Version())
	row, err := s.repo.UpsertOperatorRole(ctx, db.UpsertOperatorRoleParams{Key: key, Name: t.Name, Permissions: templates.Strings(t.Permissions), Builtin: true, TemplateVersion: &v})
	if err != nil {
		return failDiag[OperatorRoleView](CodePersist, "reset role: "+err.Error())
	}
	return httpx.Ok(toRoleView(row), CodeRoleSaved)
}

// roleSetCache keeps each role's resolved set for a few seconds so the authenticator does not read the
// database on every request, yet an edited role reaches operators within seconds.
type roleSetCache struct {
	mu   sync.Mutex
	ttl  time.Duration
	data map[string]cached
	load func(ctx context.Context, role string) access.Set
}
type cached struct {
	set access.Set
	at  time.Time
}

func newRoleSetCache(load func(ctx context.Context, role string) access.Set) *roleSetCache {
	return &roleSetCache{ttl: 10 * time.Second, data: map[string]cached{}, load: load}
}

func (c *roleSetCache) get(ctx context.Context, role string) access.Set {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.data[role]; ok && time.Since(v.at) < c.ttl {
		return v.set
	}
	set := c.load(ctx, role)
	c.data[role] = cached{set: set, at: time.Now()}
	return set
}

var _ = uuid.Nil

// legacyAdminPerm maps an operator permission to the coarse name the admin console still gates on
// (admin:config, admin:money, ...). Kept so the console keeps working while its screens move to the new keys.
func legacyAdminPerm(k string) string {
	switch {
	case strings.HasPrefix(k, "admin.config."):
		return "admin:config"
	case strings.HasPrefix(k, "admin.providers."), strings.HasPrefix(k, "admin.partner-config."):
		return "admin:providers"
	case strings.HasPrefix(k, "admin.businesses."):
		return "admin:businesses"
	case strings.HasPrefix(k, "admin.operators."), strings.HasPrefix(k, "admin.roles."):
		return "admin:users"
	case strings.HasPrefix(k, "admin.money."):
		return "admin:money"
	case strings.HasPrefix(k, "admin.ops."), strings.HasPrefix(k, "admin.codes."), strings.HasPrefix(k, "admin.audit."):
		return "admin:dashboards"
	case strings.HasPrefix(k, "admin.support."):
		return "admin:support"
	}
	return ""
}

// permsForView is what the console receives for an operator: every key their role holds plus the coarse
// legacy names derived from them.
func (s *service) permsForView(ctx context.Context, role string) []string {
	perms, _ := s.rolePerms(ctx, role)
	seen := map[string]bool{}
	out := []string{}
	for _, p := range perms {
		k := string(p)
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
		if l := legacyAdminPerm(k); l != "" && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}
