package codebuddy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
)

func fptr(v float64) *float64 { return &v }

// FetchAccount reports the signed-in CodeBuddy/WorkBuddy account identity.
func (p *Plugin) FetchAccount(_ context.Context, _ store.ProviderConnection, cred store.ApiCredential) (*store.AccountInfo, error) {
	acct := store.DeriveAccountInfo(cred)
	if acct == nil {
		acct = &store.AccountInfo{}
	}
	if claims := codebuddyJWTClaims(cred.Value); claims != nil {
		if acct.AccountID == "" {
			if v, _ := claims["sub"].(string); v != "" {
				acct.AccountID = v
			}
		}
		if acct.DisplayName == "" {
			if v, _ := claims["nickname"].(string); v != "" {
				acct.DisplayName = v
			} else if v, _ := claims["name"].(string); v != "" {
				acct.DisplayName = v
			}
		}
		if acct.Username == "" {
			if v, _ := claims["preferred_username"].(string); v != "" {
				acct.Username = v
			}
		}
		if acct.Email == "" {
			if v, _ := claims["email"].(string); v != "" {
				acct.Email = v
			}
		}
	}
	if acct.Plan == "" {
		acct.Plan = "WorkBuddy"
	}
	acct.AuthKind = "oauth"
	acct.FetchedAt = time.Now().UnixMilli()
	return acct, nil
}

func cbCapacity(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		if n < 0 {
			n = 0
		}
		return n, true
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(n), "%f", &f); err == nil && f >= 0 {
			return f, true
		}
	}
	return 0, false
}

func cbCreditTotals(rows []any) (total, remaining float64) {
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if row == nil {
			continue
		}
		limit, ok := cbCapacity(row["CycleTotalCapacity"])
		if !ok || limit == 0 {
			continue
		}
		used, hasUsed := cbCapacity(row["CycleUsedCapacity"])
		left, hasLeft := cbCapacity(row["CycleRemainCapacity"])
		if !hasUsed && !hasLeft {
			continue
		}
		total += limit
		rem := left
		if !hasLeft {
			rem = limit - used
		}
		if rem < 0 {
			rem = 0
		}
		if rem > limit {
			rem = limit
		}
		remaining += rem
	}
	return total, remaining
}

// FetchQuota reads CodeBuddy/WorkBuddy credit balance from the billing endpoints.
func (p *Plugin) FetchQuota(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.QuotaSnapshot, error) {
	domain := resolveDomain(conn)
	isCN := strings.HasSuffix(strings.ToLower(domain), "codebuddy.cn") || strings.HasSuffix(strings.ToLower(domain), "workbuddy.cn") || strings.Contains(strings.ToLower(domain), "tencent.com")
	billingBase := "https://www.workbuddy.ai"
	if isCN {
		billingBase = "https://www.codebuddy.cn"
	}
	post := func(url, body, ua, ideType string) (map[string]any, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte(body)))
		if err != nil {
			return nil, err
		}
		buildHeaders(req.Header, conn, cred, "")
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		if ideType != "" {
			req.Header.Set("X-IDE-Type", ideType)
		}
		resp, err := httpx.DoJSONOrSSE(ctx, "codebuddy-quota", req, conn.ProxyURL, false)
		if err != nil {
			return nil, err
		}
		var env struct {
			Code int             `json:"code"`
			Msg  string          `json:"msg"`
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(resp.Body, &env) != nil {
			return nil, fmt.Errorf("CodeBuddy 额度响应解析失败")
		}
		if env.Code != 0 {
			return nil, fmt.Errorf("CodeBuddy 额度请求失败: code=%d %s", env.Code, env.Msg)
		}
		var data map[string]any
		if err := json.Unmarshal(env.Data, &data); err != nil {
			return nil, fmt.Errorf("CodeBuddy 额度数据无效")
		}
		return data, nil
	}
	// 1) Modern summary endpoint
	if data, err := post(billingBase+"/billing/meter/get-user-resource-summary", "{}", "WorkBuddy/5.9.3", "WorkBuddy"); err == nil {
		if snap := parseCodebuddySummary(data); snap != nil {
			snap.Provider = "codebuddy"
			return snap, nil
		}
	}
	// 2) Legacy resource endpoint
	now := time.Now().UTC().Add(8 * time.Hour)
	begin := now.Format("2006-01-02 15:04:05")
	end := now.AddDate(101, 0, 0).Format("2006-01-02 15:04:05")
	body := fmt.Sprintf(`{"PageNumber":1,"PageSize":100,"ProductCode":"p_tcaca","Status":[0,3],"PackageEndTimeRangeBegin":%q,"PackageEndTimeRangeEnd":%q}`, begin, end)
	if data, err := post(billingBase+"/v2/billing/meter/get-user-resource", body, "", ""); err == nil {
		if snap := parseCodebuddyResource(data); snap != nil {
			snap.Provider = "codebuddy"
			return snap, nil
		}
	}
	return nil, fmt.Errorf("CodeBuddy 额度接口未返回可用数据")
}

func parseCodebuddySummary(data map[string]any) *store.QuotaSnapshot {
	packages, _ := data["Packages"].([]any)
	groups, _ := data["CreditGroups"].([]any)
	var planRows, extraRows []any
	for _, raw := range groups {
		row, _ := raw.(map[string]any)
		if row == nil {
			continue
		}
		if row["Kind"] == "plan_base" {
			planRows = append(planRows, row)
		} else {
			extraRows = append(extraRows, row)
		}
	}
	pt, pr := cbCreditTotals(planRows)
	et, er := cbCreditTotals(extraRows)
	total := pt + et
	remaining := pr + er
	if total == 0 {
		total, remaining = cbCreditTotals(packages)
	}
	var prepaid float64
	hasPrepaid := false
	for _, raw := range packages {
		row, _ := raw.(map[string]any)
		if row == nil {
			continue
		}
		if _, hasCycle := cbCapacity(row["CycleTotalCapacity"]); hasCycle {
			continue
		}
		if bal, ok := cbCapacity(row["CycleRemainCapacity"]); ok {
			prepaid += bal
			hasPrepaid = true
		}
	}
	if total == 0 && !hasPrepaid {
		return nil
	}
	remaining += prepaid
	windows := []store.QuotaWindow{{ID: "credits", Unit: "credits", Remaining: fptr(remaining), Priority: true}}
	if total > 0 && !hasPrepaid {
		windows[0].Total = fptr(total)
		used := 1 - remaining/total
		if used < 0 {
			used = 0
		}
		if used > 1 {
			used = 1
		}
		windows[0].Used = fptr(used)
	}
	if pt > 0 && et > 0 {
		windows = append(windows,
			store.QuotaWindow{ID: "plan-credits", Unit: "credits", Remaining: fptr(pr), Total: fptr(pt), Used: fptr(1 - pr/pt), Aside: true},
			store.QuotaWindow{ID: "extra-credits", Unit: "credits", Remaining: fptr(er), Total: fptr(et), Used: fptr(1 - er/et), Aside: true},
		)
	}
	if hasPrepaid {
		windows = append(windows, store.QuotaWindow{ID: "prepaid-credits", Unit: "credits", Remaining: fptr(prepaid), Aside: true})
	}
	details := map[string]any{"prepaid": prepaid, "totalCycleCredits": total}
	if paid, ok := data["IsPaidUser"].(bool); ok {
		if paid {
			details["plan"] = "Pro"
		} else {
			details["plan"] = "Free plan"
		}
	}
	return &store.QuotaSnapshot{
		FetchedAt: time.Now().UnixMilli(),
		Allowance: &store.QuotaAllowance{State: "known", Windows: windows},
		Details:   details,
	}
}

func parseCodebuddyResource(data map[string]any) *store.QuotaSnapshot {
	root := data
	if resp, ok := data["Response"].(map[string]any); ok {
		root = resp
	}
	inner, _ := root["Data"].(map[string]any)
	if inner == nil {
		inner = root
	}
	accounts, _ := inner["Accounts"].([]any)
	totalDosage, _ := cbCapacity(inner["TotalDosage"])
	var remain, used, size float64
	for _, raw := range accounts {
		acc, _ := raw.(map[string]any)
		if acc == nil {
			continue
		}
		cycleSize, _ := cbCapacity(acc["CycleCapacitySize"])
		cycleRemain, _ := cbCapacity(acc["CycleCapacityRemain"])
		cycleUsed, _ := cbCapacity(acc["CycleCapacityUsed"])
		if cycleSize > 0 {
			r := cycleRemain
			if r < 0 {
				r = 0
			}
			if r > cycleSize {
				r = cycleSize
			}
			u := cycleSize - r
			if cycleUsed > u {
				u = cycleUsed
				if cycleSize >= u {
					r = cycleSize - u
				}
			}
			remain += r
			used += u
			size += cycleSize
			continue
		}
		cs, _ := cbCapacity(acc["CapacitySize"])
		cr, _ := cbCapacity(acc["CapacityRemain"])
		cu, _ := cbCapacity(acc["CapacityUsed"])
		if cu == 0 && cs > cr {
			cu = cs - cr
		}
		remain += cr
		used += cu
		size += cs
	}
	if totalDosage > size {
		size = totalDosage
		if d := size - remain; d > used {
			used = d
		}
	}
	if len(accounts) == 0 {
		return nil
	}
	win := store.QuotaWindow{ID: "credits", Unit: "credits", Remaining: fptr(maxF(0, remain)), Priority: true}
	if size > 0 {
		win.Total = fptr(size)
		win.Used = fptr(minF(1, maxF(0, 1-remain/size)))
	}
	return &store.QuotaSnapshot{
		FetchedAt: time.Now().UnixMilli(),
		Allowance: &store.QuotaAllowance{State: "known", Windows: []store.QuotaWindow{win}},
		Details:   map[string]any{"remain": remain, "used": used, "size": size, "packs": len(accounts), "totalDosage": totalDosage},
	}
}

func maxF(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
func minF(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func codebuddyJWTClaims(token string) map[string]any {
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
