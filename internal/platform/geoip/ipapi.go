package geoip

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// ipapiResolver resolves an IP to "City, CC" via a hosted lookup (ip-api.com by default — free, no
// key). Selecting it (provider.geoip = ipapi) is an explicit, admin-made choice because it sends the
// user's IP to a third party; the default stays noop. The call has a tight timeout and never blocks or
// fails a login — any error or a private IP yields "" (unknown location).
type ipapiResolver struct {
	baseURL string
	client  *http.Client
}

// NewIPAPI builds the hosted resolver. baseURL overrides the endpoint for tests; "" uses ip-api.com.
func NewIPAPI(baseURL string) Resolver {
	if baseURL == "" {
		baseURL = "http://ip-api.com/json"
	}
	return &ipapiResolver{
		baseURL: strings.TrimRight(baseURL, "/"),
		client:  &http.Client{Timeout: 2 * time.Second},
	}
}

func (r *ipapiResolver) Name() string { return "ipapi" }

type ipapiResp struct {
	Status      string `json:"status"`
	City        string `json:"city"`
	Country     string `json:"country"`
	CountryCode string `json:"countryCode"`
}

func (r *ipapiResolver) Lookup(ctx context.Context, ip string) (string, error) {
	if isPrivateOrEmpty(ip) {
		return "", nil
	}
	// A short per-call timeout on top of the client timeout, bounded by the caller's ctx.
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	url := fmt.Sprintf("%s/%s?fields=status,city,country,countryCode", r.baseURL, ip)
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, url, nil)
	if err != nil {
		return "", nil // never fail a login over geo
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return "", nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil
	}
	var body ipapiResp
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Status != "success" {
		return "", nil
	}
	cc := body.CountryCode
	if cc == "" {
		cc = body.Country
	}
	switch {
	case body.City != "" && cc != "":
		return body.City + ", " + cc, nil
	case cc != "":
		return cc, nil
	default:
		return "", nil
	}
}

// isPrivateOrEmpty reports whether ip is empty, loopback, or in a private/link-local range — for which
// a geo lookup is meaningless and must be skipped (no external call).
func isPrivateOrEmpty(ip string) bool {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return true
	}
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return true
	}
	return parsed.IsLoopback() || parsed.IsPrivate() || parsed.IsLinkLocalUnicast() || parsed.IsUnspecified()
}
