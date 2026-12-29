package claude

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

// FetchAccount reports the signed-in Claude account identity (best-effort from credential context).
func (p *Plugin) FetchAccount(_ context.Context, _ store.ProviderConnection, cred store.ApiCredential) (*store.AccountInfo, error) {
	acct := store.DeriveAccountInfo(cred)
	if acct == nil {
		acct = &store.AccountInfo{}
	}
	if acct.Plan == "" {
		acct.Plan = "Claude Pro / Max"
	}
	acct.AuthKind = "oauth"
	acct.FetchedAt = time.Now().UnixMilli()
	return acct, nil
}

// FetchQuota reads Claude's OAuth usage windows (5h / weekly family meters).
func (p *Plugin) FetchQuota(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.QuotaSnapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.anthropic.com/api/oauth/usage", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cred.Value)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	resp, err := httpx.DoJSONOrSSE(ctx, "claude-quota", req, conn.ProxyURL, false)
	if err != nil {
		return nil, err
	}
	type usageWindow struct {
		Utilization *float64 `json:"utilization"`
		ResetsAt    string   `json:"resets_at"`
	}
	var payload map[string]usageWindow
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, err
	}
	keys := []string{"five_hour", "seven_day", "seven_day_opus", "seven_day_sonnet", "seven_day_oauth_apps", "seven_day_cowork", "iguana_necktie"}
	var windows []store.QuotaWindow
	known := false
	for _, key := range keys {
		w, ok := payload[key]
		if !ok {
			continue
		}
		q := store.QuotaWindow{ID: key, Unit: "percent"}
		if w.Utilization != nil {
			used := *w.Utilization
			if used < 0 {
				used = 0
			}
			if used > 1 {
				used = 1
			}
			q.Used = fptr(used)
			q.Remaining = fptr(1 - used)
			q.Total = fptr(1)
			known = true
		}
		switch {
		case key == "five_hour":
			q.SpanMs = ptrI64(5 * 3600 * 1000)
			q.Priority = true
		case strings.HasPrefix(key, "seven_day"):
			q.SpanMs = ptrI64(7 * 24 * 3600 * 1000)
			if key == "seven_day" {
				q.Priority = true
			} else {
				q.Aside = true
			}
		default:
			q.Aside = true
		}
		if w.ResetsAt != "" {
			if t, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil {
				q.ResetsAtMs = ptrI64(t.UnixMilli())
			}
		}
		windows = append(windows, q)
	}
	state := "unknown"
	if known {
		state = "known"
	}
	return &store.QuotaSnapshot{
		FetchedAt: time.Now().UnixMilli(),
		Provider:  "claude",
		Allowance: &store.QuotaAllowance{State: state, Windows: windows},
	}, nil
}

func ptrI64(v int64) *int64 { return &v }
