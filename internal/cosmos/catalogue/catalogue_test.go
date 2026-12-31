package catalogue

import (
	"strings"
	"testing"
)

func TestCatalogue_KeysAndCodeNumbersAreUniqueAndDense(t *testing.T) {
	seenKey, seenNo := map[Perm]bool{}, map[int]bool{}
	for _, p := range All() {
		if p.Key == "" || p.Label == "" {
			t.Errorf("permission with empty key/label: %+v", p)
		}
		if seenKey[p.Key] {
			t.Errorf("duplicate key %s", p.Key)
		}
		seenKey[p.Key] = true
		if p.CodeNo <= 0 || seenNo[p.CodeNo] {
			t.Errorf("%s: code number %d is missing or reused", p.Key, p.CodeNo)
		}
		seenNo[p.CodeNo] = true
	}
	if len(All()) != MaxCodeNo() {
		t.Errorf("code numbers must be dense 1..%d with no gaps, have %d permissions", MaxCodeNo(), len(All()))
	}
}

func TestCatalogue_EveryEntryIsWellFormed(t *testing.T) {
	kinds := map[Kind]bool{KindGate: true, KindView: true, KindAct: true, KindField: true, KindQuery: true, KindExport: true, KindSelf: true, KindFeature: true, KindQuota: true, KindStanding: true}
	effects := map[Effect]bool{EffectGate: true, EffectLock: true, EffectDisable: true, EffectHide: true, EffectRedact: true, EffectMeter: true, EffectUpsell: true}
	for _, p := range All() {
		if !kinds[p.Kind] {
			t.Errorf("%s: unknown kind %q", p.Key, p.Kind)
		}
		if !effects[p.Effect] {
			t.Errorf("%s: unknown effect %q", p.Key, p.Effect)
		}
		if !strings.HasPrefix(string(p.Key), p.Domain+".") {
			t.Errorf("%s: key must start with its domain %q", p.Key, p.Domain)
		}
		if p.Kind == KindQuery && p.Grantable {
			t.Errorf("%s: search/filter controls ride on their screen's view permission and are not grantable (D22-5)", p.Key)
		}
	}
}

func TestCatalogue_DefaultEffects(t *testing.T) {
	// D22-27: default Lock for actions, Hide for views.
	if p := MustGet(PermOrderCancel); p.Effect != EffectLock {
		t.Errorf("order.cancel effect = %s, want lock", p.Effect)
	}
	if p := MustGet(PermOrderBoardView); p.Effect != EffectHide {
		t.Errorf("order.board.view effect = %s, want hide", p.Effect)
	}
}

func TestCatalogue_OwnerFloorAndSignInRules(t *testing.T) {
	for _, k := range []Perm{PermOrgAccountDelete, PermTeamRolesCreate, PermTeamRolesUpdate, PermTeamAccessGrant, PermTeamAccessRevoke} {
		if !MustGet(k).Protected {
			t.Errorf("%s must be in the owner floor (D22-8)", k)
		}
	}
	for _, k := range []Perm{PermAuthLogin, PermAuthLogout} {
		if MustGet(k).Revocable {
			t.Errorf("%s is a sign-in rule and must not be revocable per person (D22-36)", k)
		}
	}
	if p := MustGet(PermOrgSettingsView); !p.Baseline || !p.Revocable {
		t.Errorf("org.settings.view should be a revocable baseline permission, got %+v", p)
	}
}

func TestCatalogue_PlanGatedPermissionsDeclareTheirFeature(t *testing.T) {
	want := map[Perm]string{PermReportExportCsv: "csv_export", PermAisnapUse: "ai_snap", PermPaymentRefundApprove: "refund_approvals"}
	for k, f := range want {
		if got := MustGet(k).Requires; got != f {
			t.Errorf("%s requires %q, want %q", k, got, f)
		}
	}
}
