package xai

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
)

func fptr(v float64) *float64 { return &v }
func iptr(v int64) *int64     { return &v }

func (p *Plugin) FetchAccount(_ context.Context, _ store.ProviderConnection, cred store.ApiCredential) (*store.AccountInfo, error) {
	acct := store.DeriveAccountInfo(cred)
	if acct == nil {
		acct = &store.AccountInfo{}
	}
	if acct.Plan == "" {
		acct.Plan = "xAI Grok"
	}
	acct.AuthKind = "oauth"
	acct.FetchedAt = time.Now().UnixMilli()
	return acct, nil
}

func xaiHeaders(req *http.Request, token string) {
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("x-xai-token-auth", "xai-grok-cli")
	req.Header.Set("x-grok-client-version", "1.0.62")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", "grok-pager/1.0.62 grok-shell/1.0.62 (macos; aarch64)")
}

func xaiNum(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok {
			return v, true
		}
	}
	return 0, false
}

func xaiStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// FetchQuota reads xAI Grok's billing/credit windows.
func (p *Plugin) FetchQuota(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.QuotaSnapshot, error) {
	fetch := func(url string) (map[string]any, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		xaiHeaders(req, cred.Value)
		resp, err := httpx.DoJSONOrSSE(ctx, "xai-quota", req, conn.ProxyURL, false)
		if err != nil {
			return nil, err
		}
		var payload map[string]any
		if err := json.Unmarshal(resp.Body, &payload); err != nil {
			return nil, err
		}
		return payload, nil
	}
	base, err := fetch("https://cli-chat-proxy.grok.com/v1/billing")
	if err != nil {
		return nil, err
	}
	cfg, _ := base["config"].(map[string]any)
	if cfg == nil {
		cfg = map[string]any{}
	}
	// Merge credits-format payload (weekly credits) over base monthly config.
	if credits, err := fetch("https://cli-chat-proxy.grok.com/v1/billing?format=credits"); err == nil {
		if ccfg, ok := credits["config"].(map[string]any); ok {
			for k, v := range ccfg {
				if k != "billingPeriodStart" && k != "billingPeriodEnd" && k != "billing_period_start" && k != "billing_period_end" {
					cfg[k] = v
				}
			}
		}
	}
	var windows []store.QuotaWindow
	known := false
	if pct, ok := xaiNum(cfg, "creditUsagePercent", "credit_usage_percent"); ok {
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		q := store.QuotaWindow{ID: "credit-period", Unit: "percent", Used: fptr(pct / 100), Remaining: fptr(1 - pct/100), Total: fptr(1), Priority: true}
		if period, ok := cfg["currentPeriod"].(map[string]any); ok {
			if end, err := time.Parse(time.RFC3339, xaiStr(period, "end")); err == nil {
				q.ResetsAtMs = iptr(end.UnixMilli())
			}
			if start, err := time.Parse(time.RFC3339, xaiStr(period, "start")); err == nil && q.ResetsAtMs != nil && *q.ResetsAtMs > start.UnixMilli() {
				q.SpanMs = iptr(*q.ResetsAtMs - start.UnixMilli())
			}
		}
		windows = append(windows, q)
		known = true
	}
	if limit, ok := xaiNum(cfg, "monthlyLimit", "monthly_limit"); ok {
		if used, ok2 := xaiNum(cfg, "used"); ok2 {
			remaining := limit - used
			if remaining < 0 {
				remaining = 0
			}
			q := store.QuotaWindow{ID: "monthly-spend", Unit: "currency", Total: fptr(limit), Remaining: fptr(remaining)}
			if limit > 0 {
				q.Used = fptr((limit - remaining) / limit)
				known = true
			}
			if end, err := time.Parse(time.RFC3339, xaiStr(cfg, "monthlyBillingPeriodEnd", "monthly_billing_period_end", "billingPeriodEnd", "billing_period_end")); err == nil {
				q.ResetsAtMs = iptr(end.UnixMilli())
			}
			windows = append(windows, q)
		}
	}
	state := "unknown"
	if known {
		state = "known"
	}
	return &store.QuotaSnapshot{
		FetchedAt: time.Now().UnixMilli(),
		Provider:  "xai",
		Allowance: &store.QuotaAllowance{State: state, Windows: windows},
	}, nil
}
