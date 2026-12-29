package codex

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
)

func fptr(v float64) *float64 { return &v }
func iptr(v int64) *int64     { return &v }

// FetchAccount derives the Codex account identity from context + JWT claims.
func (p *Plugin) FetchAccount(_ context.Context, _ store.ProviderConnection, cred store.ApiCredential) (*store.AccountInfo, error) {
	acct := store.DeriveAccountInfo(cred)
	if acct == nil {
		acct = &store.AccountInfo{}
	}
	if claims := jwtClaims(cred.Value); claims != nil {
		if acct.Email == "" {
			if v, _ := claims["email"].(string); v != "" {
				acct.Email = v
			}
		}
		if acct.DisplayName == "" {
			if v, _ := claims["name"].(string); v != "" {
				acct.DisplayName = v
			}
		}
		if auth, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
			if v, _ := auth["chatgpt_plan_type"].(string); v != "" && acct.Plan == "" {
				acct.Plan = v
			}
			if v, _ := auth["chatgpt_account_id"].(string); v != "" && acct.AccountID == "" {
				acct.AccountID = v
			}
		}
	}
	if acct.Plan == "" {
		acct.Plan = "ChatGPT Plus / Pro"
	}
	if acct.DisplayName == "" && acct.Email == "" && acct.CustomName == "" {
		plan := strings.TrimSpace(acct.Plan)
		if plan != "" {
			acct.DisplayName = "ChatGPT " + strings.ToUpper(plan[:1]) + plan[1:]
		}
	}
	acct.AuthKind = "oauth"
	acct.FetchedAt = time.Now().UnixMilli()
	return acct, nil
}

func jwtClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

type codexWindow struct {
	UsedPercent       *float64 `json:"used_percent"`
	LimitWindowSecond *float64 `json:"limit_window_seconds"`
	ResetAt           *float64 `json:"reset_at"`
}

type codexRateLimit struct {
	Allowed         *bool        `json:"allowed"`
	LimitReached    *bool        `json:"limit_reached"`
	PrimaryWindow   *codexWindow `json:"primary_window"`
	SecondaryWindow *codexWindow `json:"secondary_window"`
}

// FetchQuota reads ChatGPT's Codex usage/rate-limit windows.
func (p *Plugin) FetchQuota(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.QuotaSnapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://chatgpt.com/backend-api/wham/usage", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cred.Value)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "codex_cli_rs/0.76.0 (Debian 13.0.0; x86_64) WindowsTerminal")
	if acctID := httpx.MapString(cred.Context, "accountId", "chatgptAccountId"); acctID != "" {
		req.Header.Set("Chatgpt-Account-Id", acctID)
	}
	resp, err := httpx.DoJSONOrSSE(ctx, "codex-quota", req, conn.ProxyURL, false)
	if err != nil {
		return nil, err
	}
	var payload struct {
		RateLimit       *codexRateLimit `json:"rate_limit"`
		CodeReviewLimit *codexRateLimit `json:"code_review_rate_limit"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, err
	}
	var windows []store.QuotaWindow
	known := false
	add := func(id string, info *codexRateLimit, aside bool) {
		if info == nil {
			return
		}
		if (info.Allowed != nil && !*info.Allowed) || (info.LimitReached != nil && *info.LimitReached) {
			windows = append(windows, store.QuotaWindow{ID: id + "-denied", Remaining: fptr(0), Unit: "requests", Aside: aside})
			known = true
		}
		for _, pair := range []struct {
			name string
			win  *codexWindow
		}{{"primary", info.PrimaryWindow}, {"secondary", info.SecondaryWindow}} {
			w := pair.win
			if w == nil {
				continue
			}
			q := store.QuotaWindow{ID: id + "-" + pair.name, Unit: "percent", Aside: aside}
			if w.UsedPercent != nil {
				pct := *w.UsedPercent / 100
				if pct < 0 {
					pct = 0
				}
				if pct > 1 {
					pct = 1
				}
				q.Used = fptr(pct)
				q.Remaining = fptr(1 - pct)
				q.Total = fptr(1)
				known = true
			}
			if w.LimitWindowSecond != nil && *w.LimitWindowSecond > 0 {
				q.SpanMs = iptr(int64(*w.LimitWindowSecond) * 1000)
			}
			if w.ResetAt != nil && *w.ResetAt > 0 {
				q.ResetsAtMs = iptr(int64(*w.ResetAt) * 1000)
			}
			windows = append(windows, q)
		}
	}
	add("shared", payload.RateLimit, false)
	add("code-review", payload.CodeReviewLimit, true)
	// Mark shared-primary/secondary as priority.
	for i := range windows {
		if windows[i].ID == "shared-primary" {
			windows[i].Priority = true
		}
	}
	state := "unknown"
	if known {
		state = "known"
	}
	return &store.QuotaSnapshot{
		FetchedAt: time.Now().UnixMilli(),
		Provider:  "codex",
		Allowance: &store.QuotaAllowance{State: state, Windows: windows},
	}, nil
}
