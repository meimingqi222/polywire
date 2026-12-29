package qoder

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
		acct.Plan = "Qoder"
	}
	acct.AuthKind = "oauth"
	acct.FetchedAt = time.Now().UnixMilli()
	return acct, nil
}

func qoderOpenAPIHost(cred store.ApiCredential) string {
	site := strings.ToLower(httpx.MapString(cred.Context, "site"))
	if site == "qoder-cn" || site == "cn" {
		return "https://openapi.qoder.com.cn"
	}
	return "https://openapi.qoder.sh"
}

func qoderNum(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok {
			return v, true
		}
	}
	return 0, false
}

func qoderUsageHeaders(req *http.Request, token string) {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Cosy-ClientType", "10")
	req.Header.Set("User-Agent", "Qoder")
}

// FetchQuota reads Qoder's account usage pools via the saved device token.
func (p *Plugin) FetchQuota(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.QuotaSnapshot, error) {
	deviceToken := httpx.MapString(cred.Context, "deviceToken")
	if deviceToken == "" {
		return nil, errMissingDeviceToken
	}
	openapi := qoderOpenAPIHost(cred)
	fetch := func(path string) (map[string]any, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, openapi+path, nil)
		if err != nil {
			return nil, err
		}
		qoderUsageHeaders(req, deviceToken)
		resp, err := httpx.DoJSONOrSSE(ctx, "qoder-quota", req, conn.ProxyURL, false)
		if err != nil {
			return nil, err
		}
		var out map[string]any
		if err := json.Unmarshal(resp.Body, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	envelope, err := fetch("/sash/api/v2/me/usage")
	if err != nil {
		return nil, err
	}
	displayMode, _ := envelope["displayMode"].(string)
	var usage map[string]any
	plan := ""
	if displayMode == "enterprise" {
		plan = "Enterprise"
		if ent, err := fetch("/api/v2/quota/usage"); err == nil {
			if uid := httpx.MapString(cred.Context, "uid"); uid == "" || ent["userId"] == nil || strings.TrimSpace(toString(ent["userId"])) == uid {
				usage = ent
			}
		}
	} else {
		usage, _ = envelope["qoderUsage"].(map[string]any)
	}
	if usage == nil {
		return &store.QuotaSnapshot{
			FetchedAt: time.Now().UnixMilli(),
			Provider:  "qoder",
			Allowance: &store.QuotaAllowance{State: "unknown", Windows: []store.QuotaWindow{}},
			Details:   map[string]any{"plan": plan, "note": "Qoder 用量数据不可用"},
		}, nil
	}
	if plan == "" {
		if ut, ok := usage["userType"].(string); ok && ut != "" {
			if ut == "personal_standard" {
				plan = "Free"
			} else {
				plan = ut
			}
		} else if ut, ok := usage["user_type"].(string); ok && ut != "" {
			plan = ut
		}
	}
	var expiresAt *int64
	if exp, ok := qoderNum(usage, "expiresAt", "expires_at"); ok && exp > 0 {
		v := int64(exp)
		if v < 1e12 {
			v *= 1000
		}
		expiresAt = &v
	}
	var windows []store.QuotaWindow
	addPool := func(raw any, id string, aside bool) {
		block, _ := raw.(map[string]any)
		if block == nil {
			return
		}
		total, ok := qoderNum(block, "total", "cap")
		if !ok || total <= 0 {
			return
		}
		used, hasUsed := qoderNum(block, "used")
		remaining, hasRem := qoderNum(block, "remaining")
		if !hasUsed && !hasRem {
			return
		}
		if !hasUsed {
			used = total - remaining
		}
		if used < 0 {
			used = 0
		}
		rem := total - used
		if hasRem && !hasUsed {
			rem = remaining
		}
		if rem < 0 {
			rem = 0
		}
		unit := "credits"
		if u, ok := block["unit"].(string); ok && u != "" {
			unit = u
		}
		w := store.QuotaWindow{
			ID: id, Unit: unit, Total: fptr(total), Remaining: fptr(rem),
			Used: fptr(clamp(used / total)), Aside: aside,
		}
		if id == "credits" && expiresAt != nil {
			w.ResetsAtMs = expiresAt
		}
		windows = append(windows, w)
	}
	addPool(firstNonNil(usage, "userQuota", "user_quota"), "credits", false)
	addPool(firstNonNil(usage, "addOnQuota", "add_on_quota"), "addon", true)
	addPool(firstNonNil(usage, "orgResourcePackage", "org_resource_package"), "shared", true)
	state := "unknown"
	if len(windows) > 0 {
		state = "known"
	}
	details := map[string]any{"displayMode": displayMode}
	if plan != "" {
		details["plan"] = plan
	}
	return &store.QuotaSnapshot{
		FetchedAt: time.Now().UnixMilli(),
		Provider:  "qoder",
		Allowance: &store.QuotaAllowance{State: state, Windows: windows},
		Details:   details,
	}, nil
}

var errMissingDeviceToken = &quotaError{"Qoder 缺少设备 token，请重新授权以查看额度"}

type quotaError struct{ msg string }

func (e *quotaError) Error() string { return e.msg }

func firstNonNil(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func toString(v any) string {
	s, _ := v.(string)
	return s
}

func clamp(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
