package copilot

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

// FetchAccount reports the GitHub account behind the Copilot connection.
func (p *Plugin) FetchAccount(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.AccountInfo, error) {
	acct := store.DeriveAccountInfo(cred)
	if acct == nil {
		acct = &store.AccountInfo{}
	}
	acct.AuthKind = "oauth"
	acct.FetchedAt = time.Now().UnixMilli()
	if tok := githubTokenOf(cred); tok != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user", nil)
		if err == nil {
			req.Header.Set("Authorization", "token "+tok)
			req.Header.Set("Accept", "application/vnd.github+json")
			req.Header.Set("User-Agent", "Polywire")
			if resp, err := httpx.DoJSONOrSSE(ctx, "copilot-account", req, conn.ProxyURL, false); err == nil {
				var user struct {
					Login     string `json:"login"`
					Name      string `json:"name"`
					Email     string `json:"email"`
					AvatarURL string `json:"avatar_url"`
				}
				if json.Unmarshal(resp.Body, &user) == nil {
					if user.Login != "" {
						acct.DisplayName = firstNonEmpty(acct.DisplayName, user.Name, user.Login)
						if acct.Username == "" {
							acct.Username = user.Login
						}
						if acct.AccountID == "" {
							acct.AccountID = user.Login
						}
					}
					if user.Email != "" && acct.Email == "" {
						acct.Email = user.Email
					}
					if user.AvatarURL != "" {
						acct.AvatarURL = user.AvatarURL
					}
				}
			}
		}
	}
	return acct, nil
}

func githubTokenOf(cred store.ApiCredential) string {
	if t := httpx.MapString(cred.Context, "githubToken"); t != "" {
		return t
	}
	return cred.Value
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// FetchQuota reads the Copilot subscription quota snapshot from GitHub.
func (p *Plugin) FetchQuota(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.QuotaSnapshot, error) {
	tok := githubTokenOf(cred)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/copilot_internal/user", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "token "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Polywire")
	resp, err := httpx.DoJSONOrSSE(ctx, "copilot-quota", req, conn.ProxyURL, false)
	if err != nil {
		return nil, err
	}
	type product struct {
		Remaining     float64 `json:"remaining"`
		Entitlement   float64 `json:"entitlement"`
		Unlimited     bool    `json:"unlimited"`
		PercentRemain float64 `json:"percent_remaining"`
		HasQuota      *bool   `json:"has_quota"`
	}
	var usage struct {
		Plan           string `json:"copilot_plan"`
		ResetDateUTC   string `json:"quota_reset_date_utc"`
		ResetDate      string `json:"quota_reset_date"`
		QuotaSnapshots struct {
			Premium     *product `json:"premium_interactions"`
			Chat        *product `json:"chat"`
			Completions *product `json:"completions"`
		} `json:"quota_snapshots"`
	}
	if err := json.Unmarshal(resp.Body, &usage); err != nil {
		return nil, err
	}
	var resetsAt *int64
	for _, raw := range []string{usage.ResetDateUTC, usage.ResetDate} {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			v := t.UnixMilli()
			resetsAt = &v
			break
		}
	}
	var windows []store.QuotaWindow
	unlimited := false
	for _, pair := range []struct {
		id string
		p  *product
	}{{"premium-interactions", usage.QuotaSnapshots.Premium}, {"chat", usage.QuotaSnapshots.Chat}, {"completions", usage.QuotaSnapshots.Completions}} {
		prod := pair.p
		if prod == nil {
			continue
		}
		pooledOut := pair.id == "premium-interactions" && prod.Unlimited && prod.HasQuota != nil && !*prod.HasQuota
		q := store.QuotaWindow{ID: pair.id, Unit: "requests"}
		if prod.Entitlement > 0 {
			q.Total = fptr(prod.Entitlement)
		}
		if pooledOut {
			q.Remaining = fptr(0)
			q.Used = fptr(1)
		} else {
			q.Remaining = fptr(prod.Remaining)
			if prod.Unlimited {
				q.Unlimited = true
				unlimited = true
			} else if prod.Entitlement > 0 {
				used := 1 - prod.Remaining/prod.Entitlement
				q.Used = fptr(used)
			} else if prod.PercentRemain > 0 {
				q.Used = fptr(1 - prod.PercentRemain/100)
			}
		}
		if resetsAt != nil && !q.Unlimited {
			q.ResetsAtMs = resetsAt
		}
		if pair.id == "premium-interactions" {
			q.Priority = true
		}
		windows = append(windows, q)
	}
	state := "unknown"
	if len(windows) > 0 {
		state = "known"
	}
	return &store.QuotaSnapshot{
		FetchedAt: time.Now().UnixMilli(),
		Provider:  "copilot",
		Unlimited: unlimited,
		Allowance: &store.QuotaAllowance{State: state, Windows: windows},
		Details:   map[string]any{"plan": usage.Plan},
	}, nil
}
