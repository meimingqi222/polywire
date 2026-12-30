package kimi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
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
		acct.Plan = "Kimi Code"
	}
	acct.AuthKind = "oauth"
	acct.FetchedAt = time.Now().UnixMilli()
	return acct, nil
}

func num(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	}
	return 0, false
}

// FetchQuota reads Kimi's coding usage windows.
func (p *Plugin) FetchQuota(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.QuotaSnapshot, error) {
	base := strings.TrimRight(ResolveBaseURL(conn, cred), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/usages", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cred.Value)
	resp, err := httpx.DoJSONOrSSE(ctx, "kimi-quota", req, conn.ProxyURL, false)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	type candidate struct {
		id   string
		data map[string]any
	}
	var cands []candidate
	if usage, ok := payload["usage"].(map[string]any); ok {
		cands = append(cands, candidate{"summary", usage})
	}
	if limits, ok := payload["limits"].([]any); ok {
		for i, raw := range limits {
			item, _ := raw.(map[string]any)
			if item == nil {
				continue
			}
			merged := map[string]any{}
			for k, v := range item {
				merged[k] = v
			}
			if detail, ok := item["detail"].(map[string]any); ok {
				for k, v := range detail {
					merged[k] = v
				}
			}
			if win, ok := item["window"].(map[string]any); ok {
				for k, v := range win {
					merged[k] = v
				}
			}
			name := "limit"
			if s, ok := item["name"].(string); ok && s != "" {
				name = "limit-" + s
			} else {
				name = "limit-" + itoa(i)
			}
			cands = append(cands, candidate{name, merged})
		}
	}
	var windows []store.QuotaWindow
	known := false
	for _, c := range cands {
		q := store.QuotaWindow{ID: c.id, Unit: "units"}
		total, hasTotal := num(c.data["limit"])
		usedN, hasUsed := num(c.data["used"])
		remaining, hasRem := num(c.data["remaining"])
		if !hasRem && hasTotal && hasUsed {
			remaining = total - usedN
			if remaining < 0 {
				remaining = 0
			}
			hasRem = true
		}
		if hasRem {
			q.Remaining = fptr(remaining)
			known = true
		}
		if hasTotal {
			q.Total = fptr(total)
			if total > 0 {
				if hasUsed {
					q.Used = fptr(clamp01(usedN / total))
				} else if hasRem {
					q.Used = fptr(clamp01(1 - remaining/total))
				}
			}
		}
		if abs, ok := c.data["reset_at"].(string); ok {
			if t, err := time.Parse(time.RFC3339, abs); err == nil {
				q.ResetsAtMs = iptr(t.UnixMilli())
			}
		}
		if rel, ok := num(c.data["reset_in"]); ok && rel >= 0 {
			q.ResetsAtMs = iptr(now + int64(rel*1000))
		} else if ttl, ok := num(c.data["ttl"]); ok && ttl >= 0 {
			q.ResetsAtMs = iptr(now + int64(ttl*1000))
		}
		if dur, ok := num(c.data["duration"]); ok && dur > 0 {
			if unit, ok := c.data["timeUnit"].(string); ok {
				switch strings.ToUpper(unit) {
				case "SECONDS":
					q.SpanMs = iptr(int64(dur * 1000))
				case "MINUTES":
					q.SpanMs = iptr(int64(dur * 60000))
				case "HOURS":
					q.SpanMs = iptr(int64(dur * 3600000))
				case "DAYS":
					q.SpanMs = iptr(int64(dur * 86400000))
				}
			}
		}
		if c.id == "summary" {
			q.Priority = true
		}
		windows = append(windows, q)
	}
	state := "unknown"
	if known {
		state = "known"
	}
	return &store.QuotaSnapshot{
		FetchedAt: now,
		Provider:  "kimi",
		Allowance: &store.QuotaAllowance{State: state, Windows: windows},
	}, nil
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
