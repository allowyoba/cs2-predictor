package shadow

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"cybersport-predictor/internal/platform/quota"
)

const linkUsageURL = "https://oddslink.app/v1/account/usage"

func usageEndpoint(req *http.Request) bool {
	return req.Method == http.MethodGet && req.URL.String() == linkUsageURL
}

func (o Observer) allowance(ctx context.Context) (quota.Allowance, error) {
	a, err := o.Store.ShadowAccount(ctx, o.Catalog.Source)
	if err != nil || o.Catalog.Source != "ODDSLINK" {
		return a, err
	}
	now := time.Now().UTC()
	if a.ResetAt.After(now) && (a.Remaining == 0 || now.Sub(a.ObservedAt) < 3*time.Hour) {
		return a, nil
	}
	if strings.TrimSpace(o.Catalog.Key) == "" {
		return quota.Allowance{}, ErrDeferred
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, linkUsageURL, nil)
	if err != nil {
		return quota.Allowance{}, ErrInvalid
	}
	req.Header.Set("X-API-Key", o.Catalog.Key)
	body, err := o.Catalog.Client.fetch(ctx, req, quota.Request{Provider: "ODDSLINK", Units: 1, MaxBytes: 65536, AccountCheck: true})
	if err != nil {
		return quota.Allowance{}, err
	}
	a, err = linkAllowance(body, now)
	if err != nil {
		return quota.Allowance{}, o.Catalog.Client.deferSource(ctx, "ODDSLINK", now.Add(3*time.Hour))
	}
	if err = o.Store.SaveLinkAllowance(ctx, a); err != nil {
		return quota.Allowance{}, err
	}
	return a, nil
}

func linkAllowance(body []byte, now time.Time) (quota.Allowance, error) {
	var d struct {
		Plan  string
		Limit int       `json:"requests_allowance"`
		Used  *int      `json:"requests_used_this_period"`
		Reset time.Time `json:"period_resets_at"`
		Speed int       `json:"speed_limit_per_second"`
		Last  *int      `json:"requests_last_second"`
	}
	if json.Unmarshal(body, &d) != nil || d.Plan != "free" || d.Limit <= 0 || d.Used == nil || *d.Used < 0 || !d.Reset.After(now) || d.Speed < 1 || d.Last == nil || *d.Last < 0 || *d.Last >= d.Speed {
		return quota.Allowance{}, ErrInvalid
	}
	limits, _ := quota.ShadowLimits("ODDSLINK")
	return quota.Allowance{ObservedAt: now, ResetAt: d.Reset, Remaining: max(0, min(d.Limit, limits.PerMonth)-*d.Used)}, nil
}
