package geoip
import("context";"testing")
// TestLiveIPAPI hits the REAL ip-api.com — run manually: go test ./internal/platform/geoip/ -run TestLiveIPAPI -v -tags=live
// It is skipped by default (no network in CI) via the short flag.
func TestLiveIPAPI(t *testing.T){
 if testing.Short(){ t.Skip("skipping live ip-api call in -short") }
 r:=NewIPAPI("")
 for _,ip:=range []string{"8.8.8.8","1.1.1.1","102.89.0.1"}{
  loc,err:=r.Lookup(context.Background(),ip)
  t.Logf("%-14s -> %q (err=%v)",ip,loc,err)
  if err!=nil{ t.Errorf("%s errored: %v",ip,err) }
 }
 // 8.8.8.8 is Google; expect a non-empty, US-ish location
 if loc,_:=r.Lookup(context.Background(),"8.8.8.8"); loc==""{
  t.Error("8.8.8.8 resolved to empty — the live lookup did not work")
 }
}
