package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
)

func (p *Plugin) FetchAccount(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.AccountInfo, error) {
	acct := store.DeriveAccountInfo(cred)
	if acct == nil {
		acct = &store.AccountInfo{}
	}
	acct.AuthKind = "oauth"
	acct.FetchedAt = time.Now().UnixMilli()
	if plan := p.fetchPlan(ctx, conn, cred); plan != "" {
		acct.Plan = plan
	}
	if acct.Email == "" || acct.DisplayName == "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.googleapis.com/oauth2/v2/userinfo?alt=json", nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+cred.Value)
			if resp, err := httpx.DoJSONOrSSE(ctx, "gemini-account", req, conn.ProxyURL, false); err == nil {
				var info struct {
					Email   string `json:"email"`
					Name    string `json:"name"`
					Picture string `json:"picture"`
				}
				if json.Unmarshal(resp.Body, &info) == nil {
					if info.Email != "" && acct.Email == "" {
						acct.Email = info.Email
					}
					if info.Name != "" && acct.DisplayName == "" {
						acct.DisplayName = info.Name
					}
					if info.Picture != "" {
						acct.AvatarURL = info.Picture
					}
				}
			}
		}
	}
	return acct, nil
}

func (p *Plugin) fetchPlan(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) string {
	body := []byte(`{"metadata":{"ideType":"IDE_UNSPECIFIED","platform":"PLATFORM_UNSPECIFIED","pluginType":"GEMINI"}}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://cloudcode-pa.googleapis.com/v1internal:loadCodeAssist", bytes.NewReader(body))
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+cred.Value)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "GeminiCLI/0.1.0")
	resp, err := httpx.DoJSONOrSSE(ctx, "gemini-plan", req, conn.ProxyURL, false)
	if err != nil {
		return ""
	}
	var out struct {
		CurrentTier struct {
			Name string `json:"name"`
			ID   string `json:"id"`
		} `json:"currentTier"`
		PaidTier struct {
			Name string `json:"name"`
			ID   string `json:"id"`
		} `json:"paidTier"`
	}
	if json.Unmarshal(resp.Body, &out) != nil {
		return ""
	}
	for _, v := range []string{out.PaidTier.Name, out.CurrentTier.Name, out.PaidTier.ID, out.CurrentTier.ID} {
		if v != "" {
			return v
		}
	}
	return ""
}

// FetchQuota reports the Gemini Code Assist tier (no usage windows are exposed upstream).
func (p *Plugin) FetchQuota(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.QuotaSnapshot, error) {
	plan := p.fetchPlan(ctx, conn, cred)
	details := map[string]any{"note": "Gemini Code Assist 不提供用量窗口，仅显示套餐等级"}
	if plan != "" {
		details["plan"] = plan
	}
	return &store.QuotaSnapshot{
		FetchedAt: time.Now().UnixMilli(),
		Provider:  "gemini",
		Allowance: &store.QuotaAllowance{State: "unknown", Windows: []store.QuotaWindow{}},
		Details:   details,
	}, nil
}
