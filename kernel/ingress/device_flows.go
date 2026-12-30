package ingress

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/plugins/builtin/copilot"
	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
	"github.com/meimingqi222/polywire/plugins/builtin/kimi"
	"github.com/meimingqi222/polywire/plugins/builtin/minimax"
)

// Endpoint roots for OAuth device flows; package-level so tests can point them at httptest servers.
var (
	githubDeviceOAuthBase = "https://github.com/login"
	kimiDeviceOAuthBase   = "https://auth.kimi.com"
	minimaxAccountBases   = map[string]string{
		"cn": "https://account.minimax.cn",
		"en": "https://account.minimax.io",
	}
	codebuddyRealmBases = map[string]string{
		"cn":   "https://www.workbuddy.cn",
		"intl": "https://www.workbuddy.ai",
	}
	codebuddyRealmOrigins = map[string]string{
		"cn":   "https://www.codebuddy.cn",
		"intl": "https://www.workbuddy.ai",
	}
	codebuddyRealmDomains = map[string]string{
		"cn":   "www.codebuddy.cn",
		"intl": "www.workbuddy.ai",
	}
)

type deviceFlowStart struct {
	deviceKind      string
	verificationURI string
	userCode        string
	deviceCode      string
	expiresInSec    int64
	intervalSec     int
	deviceID        string
	codeVerifier    string
	region          string
	baseURL         string
	headers         map[string]string
}

type devicePollResult struct {
	pending      bool
	slowDown     bool
	errMsg       string
	accessToken  string
	refreshToken string
	expiresInSec int64
	credCtx      map[string]any
	headers      map[string]string
	baseURL      string
}

func normalizeMiniMaxRegion(v string) string {
	if minimax.NormalizeRegion(v) == "en" {
		return "en"
	}
	return "cn"
}

func normalizeCodebuddyRealm(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "intl", "global", "en", "workbuddy":
		return "intl"
	default:
		return "cn"
	}
}

func codebuddyOAuthHeaders(origin string) map[string]string {
	return map[string]string{
		"Content-Type":     "application/json",
		"Accept":           "application/json, text/plain, */*",
		"X-Requested-With": "XMLHttpRequest",
		"Origin":           origin,
		"Referer":          origin + "/",
		"User-Agent":       "CLI/2.148.0 CodeBuddy/2.148.0",
	}
}

func doDeviceForm(ctx context.Context, proxyURL, rawURL string, form url.Values, headers map[string]string) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client, err := httpx.ClientForProxy(proxyURL)
	if err != nil {
		return 0, nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	return resp.StatusCode, b, err
}

func startDeviceFlow(ctx context.Context, pluginID, region, proxyURL string) (*deviceFlowStart, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	switch pluginID {
	case "copilot":
		form := url.Values{
			"client_id": {copilot.GitHubClientID},
			"scope":     {"read:user"},
		}
		status, body, err := doDeviceForm(ctx, proxyURL, githubDeviceOAuthBase+"/device/code", form, nil)
		if err != nil {
			return nil, fmt.Errorf("无法连接 GitHub 设备授权服务: %w", err)
		}
		var dc struct {
			DeviceCode      string `json:"device_code"`
			UserCode        string `json:"user_code"`
			VerificationURI string `json:"verification_uri"`
			ExpiresIn       int64  `json:"expires_in"`
			Interval        int    `json:"interval"`
		}
		if status < 200 || status >= 300 || json.Unmarshal(body, &dc) != nil || dc.DeviceCode == "" {
			return nil, fmt.Errorf("GitHub 设备码响应无效 (HTTP %d)", status)
		}
		return &deviceFlowStart{
			deviceKind:      "github",
			verificationURI: firstNonEmpty(dc.VerificationURI, "https://github.com/login/device"),
			userCode:        dc.UserCode,
			deviceCode:      dc.DeviceCode,
			expiresInSec:    positiveOr(dc.ExpiresIn, 900),
			intervalSec:     maxInt(dc.Interval, 5),
		}, nil

	case "kimi":
		reg := kimi.NormalizeRegion(region)
		deviceID := httpx.NewUUIDv4()
		form := url.Values{"client_id": {kimi.DefaultClientID}}
		status, body, err := doDeviceForm(ctx, proxyURL,
			kimiDeviceOAuthBase+"/api/oauth/device_authorization", form, kimi.DeviceHeaders(deviceID))
		if err != nil {
			return nil, fmt.Errorf("无法连接 Kimi 授权服务: %w", err)
		}
		var dc struct {
			DeviceCode              string `json:"device_code"`
			UserCode                string `json:"user_code"`
			VerificationURI         string `json:"verification_uri"`
			VerificationURIComplete string `json:"verification_uri_complete"`
			ExpiresIn               int64  `json:"expires_in"`
			Interval                int    `json:"interval"`
		}
		if status < 200 || status >= 300 || json.Unmarshal(body, &dc) != nil || dc.DeviceCode == "" {
			return nil, fmt.Errorf("Kimi 设备码响应无效 (HTTP %d): %s", status, truncateStr(string(body), 200))
		}
		return &deviceFlowStart{
			deviceKind:      "kimi",
			verificationURI: firstNonEmpty(dc.VerificationURIComplete, dc.VerificationURI),
			userCode:        dc.UserCode,
			deviceCode:      dc.DeviceCode,
			expiresInSec:    positiveOr(dc.ExpiresIn, 900),
			intervalSec:     maxInt(dc.Interval, 5),
			deviceID:        deviceID,
			region:          reg,
			baseURL:         kimi.APIBaseURLForRegion(reg),
		}, nil

	case "minimax":
		reg := normalizeMiniMaxRegion(region)
		v, ch := generatePKCE()
		accountBase := minimaxAccountBases[reg]
		form := url.Values{
			"client_id":             {"mcode-public"},
			"scope":                 {"agent.default"},
			"audience":              {"agent-backend"},
			"code_challenge":        {ch},
			"code_challenge_method": {"S256"},
		}
		status, body, err := doDeviceForm(ctx, proxyURL, accountBase+"/oauth2/device/code", form, nil)
		if err != nil {
			return nil, fmt.Errorf("无法连接 MiniMax 授权服务: %w", err)
		}
		var dc struct {
			DeviceCode              string `json:"device_code"`
			UserCode                string `json:"user_code"`
			VerificationURI         string `json:"verification_uri"`
			VerificationURL         string `json:"verification_url"`
			VerificationURIComplete string `json:"verification_uri_complete"`
			ExpiresIn               int64  `json:"expires_in"`
			Interval                int    `json:"interval"`
		}
		uri := ""
		if json.Unmarshal(body, &dc) == nil {
			uri = firstNonEmpty(dc.VerificationURI, dc.VerificationURL)
		}
		if status < 200 || status >= 300 || dc.DeviceCode == "" || dc.UserCode == "" || uri == "" {
			return nil, fmt.Errorf("MiniMax 设备码响应无效 (HTTP %d): %s", status, truncateStr(string(body), 200))
		}
		completeURI := dc.VerificationURIComplete
		if completeURI == "" {
			completeURI = uri + "?user_code=" + url.QueryEscape(dc.UserCode)
		}
		return &deviceFlowStart{
			deviceKind:      "minimax",
			verificationURI: completeURI,
			userCode:        dc.UserCode,
			deviceCode:      dc.DeviceCode,
			expiresInSec:    positiveOr(dc.ExpiresIn, 900),
			intervalSec:     maxInt(dc.Interval, 5),
			codeVerifier:    v,
			region:          reg,
		}, nil

	case "codebuddy", "workbuddy":
		realm := normalizeCodebuddyRealm(region)
		// WorkBuddy defaults to the international service when no region is
		// supplied, but the user can explicitly pick the domestic realm.
		if pluginID == "workbuddy" && strings.TrimSpace(region) == "" {
			realm = "intl"
		}
		apiBase := codebuddyRealmBases[realm]
		origin := codebuddyRealmOrigins[realm]
		label := "CodeBuddy"
		if pluginID == "workbuddy" {
			label = "WorkBuddy"
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiBase+"/v2/plugin/auth/state?platform=CLI", strings.NewReader("{}"))
		if err != nil {
			return nil, err
		}
		for k, v := range codebuddyOAuthHeaders(origin) {
			req.Header.Set(k, v)
		}
		client, err := httpx.ClientForProxy(proxyURL)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("无法连接 %s 授权服务: %w", label, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		var env struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				State   string `json:"state"`
				AuthURL string `json:"authUrl"`
			} `json:"data"`
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 || json.Unmarshal(body, &env) != nil || env.Code != 0 || env.Data.State == "" || env.Data.AuthURL == "" {
			return nil, fmt.Errorf("%s 授权初始化失败 (HTTP %d): %s", label, resp.StatusCode, truncateStr(string(body), 200))
		}
		return &deviceFlowStart{
			deviceKind:      "codebuddy",
			verificationURI: env.Data.AuthURL,
			deviceCode:      env.Data.State,
			expiresInSec:    900,
			intervalSec:     5,
			region:          realm,
			baseURL:         apiBase,
			headers:         codebuddyOAuthHeaders(origin),
		}, nil
	}
	return nil, fmt.Errorf("该插件暂不支持设备码登录，请使用授权登录或 API Key")
}

// pollDeviceFlow performs one non-blocking token poll for a pending device session.
// Callers hold sess.mu.
func pollDeviceFlow(sess *AuthFlowSession) devicePollResult {
	switch sess.deviceKind {
	case "github":
		form := url.Values{
			"client_id":   {copilot.GitHubClientID},
			"device_code": {sess.deviceCode},
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		}
		status, body, err := doDeviceForm(context.Background(), sess.proxyURL, githubDeviceOAuthBase+"/oauth/access_token", form, nil)
		if err != nil || status < 200 || status >= 300 {
			return devicePollResult{pending: true}
		}
		var out struct {
			AccessToken string `json:"access_token"`
			Error       string `json:"error"`
		}
		if json.Unmarshal(body, &out) != nil {
			return devicePollResult{pending: true}
		}
		if out.AccessToken != "" {
			return devicePollResult{
				accessToken: out.AccessToken,
				credCtx:     map[string]any{"githubToken": out.AccessToken, "expiresAtMs": int64(1)},
			}
		}
		if out.Error != "" && out.Error != "authorization_pending" && out.Error != "slow_down" {
			return devicePollResult{errMsg: out.Error}
		}
		return devicePollResult{pending: true}

	case "kimi":
		form := url.Values{
			"client_id":   {kimi.DefaultClientID},
			"device_code": {sess.deviceCode},
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		}
		status, body, err := doDeviceForm(context.Background(), sess.proxyURL, kimiDeviceOAuthBase+"/api/oauth/token", form, kimi.DeviceHeaders(sess.deviceID))
		if err != nil {
			return devicePollResult{pending: true}
		}
		var out struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int64  `json:"expires_in"`
			Error        string `json:"error"`
			Description  string `json:"error_description"`
		}
		if json.Unmarshal(body, &out) != nil {
			if status >= 500 {
				return devicePollResult{pending: true}
			}
			return devicePollResult{errMsg: fmt.Sprintf("Kimi Token 响应解析失败 (HTTP %d)", status)}
		}
		if out.AccessToken != "" {
			ctx := map[string]any{
				"authKind": "oauth",
				"clientId": kimi.DefaultClientID,
				"deviceId": sess.deviceID,
				"tokenUrl": kimiDeviceOAuthBase + "/api/oauth/token",
				"region":   kimi.NormalizeRegion(sess.region),
			}
			if out.RefreshToken != "" {
				ctx["refreshToken"] = out.RefreshToken
			}
			if out.ExpiresIn > 0 {
				ctx["expiresAtMs"] = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second).UnixMilli()
			}
			return devicePollResult{
				accessToken: out.AccessToken,
				credCtx:     ctx,
				baseURL:     kimi.APIBaseURLForRegion(sess.region),
			}
		}
		if out.Error == "authorization_pending" || out.Error == "slow_down" || status >= 500 {
			return devicePollResult{pending: true, slowDown: out.Error == "slow_down"}
		}
		if out.Error != "" {
			return devicePollResult{errMsg: "Kimi 授权失败: " + out.Error + " " + out.Description}
		}
		return devicePollResult{pending: true}

	case "minimax":
		accountBase := minimaxAccountBases[sess.region]
		form := url.Values{
			"client_id":     {"mcode-public"},
			"device_code":   {sess.deviceCode},
			"grant_type":    {"urn:ietf:params:oauth:grant-type:device_code"},
			"code_verifier": {sess.codeVerifier},
		}
		status, body, err := doDeviceForm(context.Background(), sess.proxyURL, accountBase+"/oauth2/token", form, nil)
		if err != nil {
			return devicePollResult{pending: true}
		}
		var out struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int64  `json:"expires_in"`
			Status       string `json:"status"`
			Error        string `json:"error"`
			Description  string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &out)
		if out.AccessToken != "" {
			ctx := map[string]any{
				"authKind": "oauth",
				"region":   sess.region,
				"tokenUrl": accountBase + "/oauth2/token",
			}
			if out.RefreshToken != "" {
				ctx["refreshToken"] = out.RefreshToken
			}
			if out.ExpiresIn > 0 {
				ctx["expiresAtMs"] = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second).UnixMilli()
			}
			return devicePollResult{
				accessToken: out.AccessToken,
				credCtx:     ctx,
				baseURL:     minimax.OAuthMessagesBaseURL(sess.region),
			}
		}
		if out.Error == "authorization_pending" || out.Error == "slow_down" ||
			out.Status == "pending" || out.Status == "slow_down" || status >= 500 {
			return devicePollResult{pending: true, slowDown: out.Error == "slow_down" || out.Status == "slow_down"}
		}
		if out.Error != "" || out.Status == "denied" || out.Status == "expired" || status >= 400 {
			msg := firstNonEmpty(out.Description, out.Error, out.Status)
			if msg == "" {
				msg = fmt.Sprintf("HTTP %d", status)
			}
			return devicePollResult{errMsg: "MiniMax 授权失败: " + msg}
		}
		return devicePollResult{pending: true}

	case "codebuddy":
		realm := normalizeCodebuddyRealm(sess.region)
		var bases []string
		if realm == "cn" {
			bases = []string{"https://www.workbuddy.cn", "https://copilot.tencent.com", "https://wb.tencentbuddy.com"}
		} else {
			bases = []string{firstNonEmpty(sess.baseURL, codebuddyRealmBases[realm])}
		}
		if sess.baseURL != "" {
			bases = append([]string{sess.baseURL}, bases...)
		}
		seen := map[string]bool{}
		uniq := bases[:0]
		for _, b := range bases {
			if !seen[b] {
				seen[b] = true
				uniq = append(uniq, b)
			}
		}
		return pollCodebuddyTokenOnBases(sess, uniq)
	}
	return devicePollResult{errMsg: "不支持的设备码登录类型"}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func positiveOr(v, def int64) int64 {
	if v > 0 {
		return v
	}
	return def
}

func maxInt(v, def int) int {
	if v > def {
		return v
	}
	return def
}

func truncateStr(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// pollCodebuddyTokenOnBases queries CodeBuddy token endpoint(s) using official CLI headers.
func pollCodebuddyTokenOnBases(sess *AuthFlowSession, bases []string) devicePollResult {
	for _, base := range bases {
		u := base + "/v2/plugin/auth/token?state=" + url.QueryEscape(sess.deviceCode)
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("User-Agent", "CLI/2.148.0 CodeBuddy/2.148.0")
		req.Header.Set("X-No-Authorization", "true")
		req.Header.Set("X-No-User-Id", "true")
		req.Header.Set("X-No-Enterprise-Id", "true")
		req.Header.Set("X-No-Department-Info", "true")
		client, err := httpx.ClientForProxy(sess.proxyURL)
		if err != nil {
			cancel()
			return devicePollResult{pending: true}
		}
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
		_ = resp.Body.Close()
		cancel()
		if resp.StatusCode >= 500 {
			continue
		}
		var env struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				AccessToken  string `json:"accessToken"`
				RefreshToken string `json:"refreshToken"`
				ExpiresIn    int64  `json:"expiresIn"`
				ExpiresAt    int64  `json:"expiresAt"`
				Domain       string `json:"domain"`
				TokenType    string `json:"tokenType"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &env) != nil {
			continue
		}
		if env.Data.AccessToken != "" {
			infDomain := env.Data.Domain
			if infDomain == "" {
				if strings.Contains(base, "workbuddy.cn") || strings.Contains(base, "tencent") {
					infDomain = "copilot.tencent.com"
				} else {
					u, _ := url.Parse(base)
					if u != nil {
						infDomain = u.Hostname()
					}
				}
			}
			ctxMap := map[string]any{"authKind": "oauth"}
			if env.Data.RefreshToken != "" {
				ctxMap["refreshToken"] = env.Data.RefreshToken
			}
			if env.Data.ExpiresAt > 0 {
				ctxMap["expiresAtMs"] = env.Data.ExpiresAt
			} else if env.Data.ExpiresIn > 0 {
				ctxMap["expiresAtMs"] = time.Now().Add(time.Duration(env.Data.ExpiresIn) * time.Second).UnixMilli()
			}
			// Best-effort account identity (uid / nickname / enterprise) for UI display.
			if acct := fetchCodebuddyLoginAccount(sess.proxyURL, base, infDomain, env.Data.AccessToken, sess.deviceCode); len(acct) > 0 {
				for k, v := range acct {
					ctxMap[k] = v
				}
			}
			return devicePollResult{
				accessToken: env.Data.AccessToken,
				credCtx:     ctxMap,
				baseURL:     base,
				headers:     map[string]string{"x-domain": infDomain},
			}
		}
	}
	return devicePollResult{pending: true}
}

func fetchCodebuddyLoginAccount(proxyURL, base, domain, accessToken, state string) map[string]any {
	origin := "https://" + domain
	if strings.Contains(base, "workbuddy.ai") || strings.Contains(base, "codebuddy.ai") {
		origin = "https://www.workbuddy.ai"
	} else if strings.Contains(base, "workbuddy.cn") || strings.Contains(base, "codebuddy.cn") || strings.Contains(base, "tencent") {
		origin = "https://www.codebuddy.cn"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	u := base + "/v2/plugin/login/account?state=" + url.QueryEscape(state)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil
	}
	for k, v := range codebuddyOAuthHeaders(origin) {
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	client, err := httpx.ClientForProxy(proxyURL)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			UID          string `json:"uid"`
			EnterpriseID string `json:"enterpriseId"`
			Nickname     string `json:"nickname"`
			Email        string `json:"email"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil || env.Code != 0 {
		return nil
	}
	out := map[string]any{}
	if env.Data.UID != "" {
		out["uid"] = env.Data.UID
		out["accountId"] = env.Data.UID
	}
	if env.Data.EnterpriseID != "" {
		out["enterpriseId"] = env.Data.EnterpriseID
	}
	if env.Data.Nickname != "" {
		out["nickname"] = env.Data.Nickname
		out["name"] = env.Data.Nickname
	}
	if env.Data.Email != "" {
		out["email"] = env.Data.Email
	}
	return out
}
