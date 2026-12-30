package pinref

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
)

type memKV struct {
	mu   sync.Mutex
	vals map[string]string
	exp  map[string]time.Time
	cnt  map[string]int64
	now  func() time.Time
}

func newMem() *memKV {
	return &memKV{vals: map[string]string{}, exp: map[string]time.Time{}, cnt: map[string]int64{}, now: time.Now}
}

func (m *memKV) alive(k string) bool {
	e, ok := m.exp[k]
	return !ok || m.now().Before(e)
}
func (m *memKV) Set(_ context.Context, k, v string, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.vals[k] = v
	m.exp[k] = m.now().Add(ttl)
	return nil
}
func (m *memKV) GetDel(_ context.Context, k string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.vals[k]
	if !ok || !m.alive(k) {
		delete(m.vals, k)
		return "", false, nil
	}
	delete(m.vals, k)
	return v, true, nil
}
func (m *memKV) Incr(_ context.Context, k string, ttl time.Duration) (int64, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.alive(k) {
		delete(m.cnt, k)
	}
	m.cnt[k]++
	if m.cnt[k] == 1 {
		m.exp[k] = m.now().Add(ttl)
	}
	return m.cnt[k], m.exp[k].Sub(m.now()), nil
}
func (m *memKV) TTLOf(_ context.Context, k string) (int64, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.alive(k) {
		return 0, 0, nil
	}
	return m.cnt[k], m.exp[k].Sub(m.now()), nil
}
func (m *memKV) Del(_ context.Context, k string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.cnt, k)
	delete(m.vals, k)
	return nil
}

var sc = Scope{BusinessID: "b1", UserID: "u1", SessionID: "s1", Purpose: PurposeRequest}

func TestRef_SingleUseAndScoped(t *testing.T) {
	st := NewWithKV(newMem(), time.Minute, 5, time.Minute)
	ctx := context.Background()
	ref, err := st.Issue(ctx, sc)
	if err != nil || ref == "" {
		t.Fatalf("issue: %v", err)
	}
	if err := st.Consume(ctx, ref, sc); err != nil {
		t.Fatalf("first consume must succeed: %v", err)
	}
	if err := st.Consume(ctx, ref, sc); err == nil {
		t.Fatal("a reference must be single-use")
	}
	for name, mut := range map[string]func(Scope) Scope{
		"purpose":  func(s Scope) Scope { s.Purpose = PurposeApprove; return s },
		"business": func(s Scope) Scope { s.BusinessID = "b2"; return s },
		"user":     func(s Scope) Scope { s.UserID = "u2"; return s },
		"session":  func(s Scope) Scope { s.SessionID = "s2"; return s },
	} {
		r, _ := st.Issue(ctx, sc)
		if err := st.Consume(ctx, r, mut(sc)); err == nil {
			t.Fatalf("a reference for another %s must be rejected", name)
		}
	}
	if err := st.Consume(ctx, "", sc); err == nil {
		t.Fatal("empty ref must be rejected")
	}
}

func TestRef_Expires(t *testing.T) {
	kv := newMem()
	now := time.Now()
	kv.now = func() time.Time { return now }
	st := NewWithKV(kv, time.Minute, 5, time.Minute)
	ref, _ := st.Issue(context.Background(), sc)
	now = now.Add(2 * time.Minute)
	if err := st.Consume(context.Background(), ref, sc); err == nil {
		t.Fatal("an expired reference must be rejected")
	}
}

func TestLockout_FiveWrongInWindow(t *testing.T) {
	st := NewWithKV(newMem(), time.Minute, 5, 15*time.Minute)
	ctx := context.Background()
	for i := 1; i <= 4; i++ {
		locked, _, _ := st.Fail(ctx, "b", "u")
		if locked {
			t.Fatalf("attempt %d must not lock", i)
		}
	}
	if locked, _, _ := st.Fail(ctx, "b", "u"); !locked {
		t.Fatal("5th wrong attempt must lock")
	}
	if l, _, _ := st.Locked(ctx, "b", "u"); !l {
		t.Fatal("must report locked")
	}
	_ = st.Reset(ctx, "b", "u")
	if l, _, _ := st.Locked(ctx, "b", "u"); l {
		t.Fatal("reset must clear the lockout")
	}
}

func guardEngine(st *Store, hasPin bool) (*gin.Engine, *int) {
	gin.SetMode(gin.TestMode)
	calls := 0
	g := GuardDeps{
		Store:     st,
		HasPin:    func(context.Context, string) (bool, error) { return hasPin, nil },
		Principal: func(*gin.Context) (string, string, string, bool) { return "b1", "u1", "s1", true },
		RU:        httpx.NewResponseUtil(messages.DefaultLocale),
	}
	r := gin.New()
	r.POST("/x", g.Require(PurposeRequest), func(c *gin.Context) { calls++; c.Status(200) })
	return r, &calls
}

func TestGuard(t *testing.T) {
	st := NewWithKV(newMem(), time.Minute, 5, time.Minute)
	// No PIN on the business → passes through.
	r, calls := guardEngine(st, false)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/x", nil))
	if w.Code != 200 || *calls != 1 {
		t.Fatalf("no PIN → must pass, got %d", w.Code)
	}
	// PIN set: missing ref → 422; bad ref → 403; good ref → 200 once, then 403.
	r, calls = guardEngine(st, true)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/x", nil))
	if w.Code != http.StatusUnprocessableEntity || *calls != 0 {
		t.Fatalf("missing ref → 422, got %d", w.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	req.Header.Set(Header, "nope")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("bad ref → 403, got %d", w.Code)
	}
	ref, _ := st.Issue(context.Background(), sc)
	for i, want := range []int{200, 403} {
		req = httptest.NewRequest(http.MethodPost, "/x", nil)
		req.Header.Set(Header, ref)
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("use %d: want %d got %d", i+1, want, w.Code)
		}
	}
}
