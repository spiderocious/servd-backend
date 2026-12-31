package geoip

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMockResolver(t *testing.T) {
	r := NewMock("")
	if r.Name() != "mock" {
		t.Fatalf("name = %q", r.Name())
	}
	// a public IP resolves to the scripted label
	if loc, _ := r.Lookup(context.Background(), "8.8.8.8"); loc != "Lagos, NG" {
		t.Errorf("public IP → %q, want Lagos, NG", loc)
	}
	// private / loopback / empty resolve to ""
	for _, ip := range []string{"127.0.0.1", "192.168.1.5", "10.0.0.1", "", "::1"} {
		if loc, _ := r.Lookup(context.Background(), ip); loc != "" {
			t.Errorf("private IP %q → %q, want empty", ip, loc)
		}
	}
	if loc, _ := NewMock("Ikeja, NG").Lookup(context.Background(), "8.8.8.8"); loc != "Ikeja, NG" {
		t.Errorf("custom label → %q", loc)
	}
}

func TestNoopResolver(t *testing.T) {
	if loc, _ := NewNoop(nil).Lookup(context.Background(), "8.8.8.8"); loc != "" {
		t.Errorf("noop → %q, want empty", loc)
	}
}

func TestIPAPIResolver(t *testing.T) {
	// private IPs never call out
	if loc, _ := NewIPAPI("http://unused").Lookup(context.Background(), "192.168.0.1"); loc != "" {
		t.Errorf("private IP should skip lookup, got %q", loc)
	}
	// a stub server returns a success body
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"status":"success","city":"Lagos","country":"Nigeria","countryCode":"NG"}`))
	}))
	defer srv.Close()
	loc, _ := NewIPAPI(srv.URL).Lookup(context.Background(), "8.8.8.8")
	if loc != "Lagos, NG" {
		t.Errorf("ipapi success → %q, want Lagos, NG", loc)
	}
	// a failure body yields "" (never an error that could affect login)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"status":"fail"}`))
	}))
	defer bad.Close()
	if loc, err := NewIPAPI(bad.URL).Lookup(context.Background(), "8.8.8.8"); loc != "" || err != nil {
		t.Errorf("ipapi fail → %q, err %v; want empty, nil", loc, err)
	}
}

func TestFromRegistry(t *testing.T) {
	r := FromRegistry(func(context.Context) Resolver { return NewMock("Abuja, NG") })
	if loc, _ := r.Lookup(context.Background(), "8.8.8.8"); loc != "Abuja, NG" {
		t.Errorf("registry adapter → %q", loc)
	}
	// nil pick degrades to ""
	if loc, _ := FromRegistry(func(context.Context) Resolver { return nil }).Lookup(context.Background(), "8.8.8.8"); loc != "" {
		t.Errorf("nil resolver → %q, want empty", loc)
	}
}
