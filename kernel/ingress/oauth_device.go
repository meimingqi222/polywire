package ingress

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
)

func init() {
	// Providers already implemented in device_flows.go share the same wrapper.
	registerOAuthDeviceWrappers()
	registerOAuthStrategy([]string{"qoder"}, newQoderStrategy())
	registerOAuthStrategy([]string{"stepfun"}, newStepfunStrategy())
	registerOAuthStrategy([]string{"zcode"}, newZcodeStrategy())
	registerOAuthStrategy([]string{"factory"}, newFactoryStrategy())
}

func registerOAuthDeviceWrappers() {
	for _, id := range []string{"copilot", "kimi", "minimax", "codebuddy", "workbuddy"} {
		pluginID := id
		registerOAuthStrategy([]string{pluginID}, &oauthStrategy{
			kind: oauthKindDevice,
			start: func(ctx context.Context, in oauthStartInput) (*oauthStartOutput, error) {
				dc, err := startDeviceFlow(ctx, pluginID, in.Region, in.ProxyURL)
				if err != nil {
					return nil, err
				}
				hint := ""
				if dc.deviceKind == "codebuddy" {
					hint = "browser_confirm"
				}
				return &oauthStartOutput{
					Kind:            oauthKindDevice,
					VerificationURL: dc.verificationURI,
					UserCode:        dc.userCode,
					DeviceCode:      dc.deviceCode,
					ExpiresInSec:    dc.expiresInSec,
					IntervalSec:     dc.intervalSec,
					BaseURL:         dc.baseURL,
					Headers:         dc.headers,
					CallbackHint:    hint,
					Data: map[string]any{
						"deviceKind":   dc.deviceKind,
						"deviceID":     dc.deviceID,
						"codeVerifier": dc.codeVerifier,
						"region":       dc.region,
					},
				}, nil
			},
			poll: func(ctx context.Context, sess *AuthFlowSession) (*oauthPollOutput, error) {
				res := pollDeviceFlow(sess)
				if res.errMsg != "" {
					return &oauthPollOutput{ErrMsg: res.errMsg}, nil
				}
				if res.accessToken != "" {
					// Only keep inference-relevant headers (x-domain for CodeBuddy) on the connection.
					reqHeaders := map[string]string{}
					for k, v := range res.headers {
						if strings.EqualFold(k, "x-domain") {
							reqHeaders["x-domain"] = v
						}
					}
					if len(reqHeaders) == 0 {
						reqHeaders = nil
					}
					return &oauthPollOutput{Credential: &oauthCredential{
						Value:   res.accessToken,
						BaseURL: res.baseURL,
						Headers: reqHeaders,
						Context: res.credCtx,
					}}, nil
				}
				return &oauthPollOutput{Pending: true, SlowDown: res.slowDown}, nil
			},
		})
	}
}

// ── Qoder / Qoder CN ──────────────────────────────────────────────

type qoderSite struct {
	id             string
	clientID       string
	deviceFlowHost string
	openapiHost    string
	apiHost        string
	deviceChat     bool
}

var qoderSites = map[string]qoderSite{
	"qoder": {
		id:             "qoder",
		clientID:       "732aef47-9cf2-46a2-95fe-4cebb5d0d1fa",
		deviceFlowHost: "https://qoder.com",
		openapiHost:    "https://openapi.qoder.sh",
		apiHost:        "https://api3.qoder.sh",
	},
	"qoder-cn": {
		id:             "qoder-cn",
		clientID:       "e883ade2-e6e3-4d6d-adf7-f92ceff5fdcb",
		deviceFlowHost: "https://qoder.cn",
		openapiHost:    "https://openapi.qoder.com.cn",
		apiHost:        "https://gateway.qoder.com.cn",
		deviceChat:     true,
	},
}

func normalizeQoderSite(region string) qoderSite {
	switch strings.ToLower(strings.TrimSpace(region)) {
	case "cn", "qoder-cn", "china":
		return qoderSites["qoder-cn"]
	default:
		return qoderSites["qoder"]
	}
}

func newQoderStrategy() *oauthStrategy {
	return &oauthStrategy{
		kind: oauthKindDevice,
		start: func(ctx context.Context, in oauthStartInput) (*oauthStartOutput, error) {
			site := normalizeQoderSite(in.Region)
			verifier, challenge := generatePKCE()
			machineID := httpx.NewUUIDv4()
			nonce := httpx.NewUUIDv4()
			q := url.Values{
				"challenge":        {challenge},
				"challenge_method": {"S256"},
				"nonce":            {nonce},
				"machine_id":       {machineID},
				"client_id":        {site.clientID},
			}
			return &oauthStartOutput{
				Kind:            oauthKindDevice,
				VerificationURL: site.deviceFlowHost + "/device/selectAccounts?" + q.Encode(),
				DeviceCode:      nonce,
				ExpiresInSec:    900,
				IntervalSec:     2,
				CallbackHint:    "browser_confirm",
				Data: map[string]any{
					"site":         site.id,
					"clientID":     site.clientID,
					"openapiHost":  site.openapiHost,
					"apiHost":      site.apiHost,
					"deviceChat":   site.deviceChat,
					"machineId":    machineID,
					"codeVerifier": verifier,
				},
			}, nil
		},
		poll: func(ctx context.Context, sess *AuthFlowSession) (*oauthPollOutput, error) {
			siteID := sessionDataString(sess, "site")
			site, ok := qoderSites[siteID]
			if !ok {
				site = qoderSites["qoder"]
			}
			openapi := firstNonEmpty(sessionDataString(sess, "openapiHost"), site.openapiHost)
			clientID := firstNonEmpty(sessionDataString(sess, "clientID"), site.clientID)
			verifier := firstNonEmpty(sessionDataString(sess, "codeVerifier"), sess.codeVerifier)
			machineID := sessionDataString(sess, "machineId")
			q := url.Values{
				"nonce":            {sess.deviceCode},
				"verifier":         {verifier},
				"challenge_method": {"S256"},
			}
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			status, raw, err := oauthDoGET(ctx, sess.proxyURL, openapi+"/api/v1/deviceToken/poll?"+q.Encode(), map[string]string{"Accept": "application/json"})
			if err != nil || status != 200 {
				return &oauthPollOutput{Pending: true}, nil
			}
			var tok struct {
				Token        string          `json:"token"`
				DeviceToken  string          `json:"device_token"`
				RefreshToken string          `json:"refresh_token"`
				UserID       string          `json:"user_id"`
				ExpiresIn    json.Number     `json:"expires_in"`
				ExpireTime   json.RawMessage `json:"expire_time"`
				ExpiresAt    json.RawMessage `json:"expires_at"`
			}
			if json.Unmarshal(raw, &tok) != nil {
				return &oauthPollOutput{Pending: true}, nil
			}
			deviceToken := firstNonEmpty(tok.Token, tok.DeviceToken)
			if deviceToken == "" {
				return &oauthPollOutput{Pending: true}, nil
			}
			// userinfo (best effort)
			var ui struct {
				ID     string `json:"id"`
				UserID string `json:"user_id"`
				Name   string `json:"name"`
				Email  string `json:"email"`
			}
			_, uiRaw, _ := oauthHTTPJSON(ctx, sess.proxyURL, http.MethodGet, openapi+"/api/v1/userinfo", map[string]string{"Authorization": "Bearer " + deviceToken}, nil, nil)
			_ = json.Unmarshal(uiRaw, &ui)
			// job token exchange
			jobToken, jobRefresh, jobExpiresAt := "", "", int64(0)
			var job struct {
				Token        string          `json:"token"`
				RefreshToken string          `json:"refresh_token"`
				ExpiresIn    json.Number     `json:"expires_in"`
				ExpireTime   json.RawMessage `json:"expire_time"`
				ExpiresAt    json.RawMessage `json:"expires_at"`
			}
			jStatus, jRaw, jErr := oauthHTTPJSON(ctx, sess.proxyURL, http.MethodPost, openapi+"/api/v1/me/jobToken", map[string]string{"Authorization": "Bearer " + deviceToken, "Content-Type": "application/json"}, map[string]string{"clientId": clientID}, nil)
			if jErr == nil && jStatus >= 200 && jStatus < 300 && json.Unmarshal(jRaw, &job) == nil && job.Token != "" {
				jobToken = job.Token
				jobRefresh = job.RefreshToken
				jobExpiresAt = qoderExpiryMs(firstRaw(job.ExpireTime, job.ExpiresAt), job.ExpiresIn.String())
			}
			if jobToken == "" {
				// CN CLI falls back to device token for chat when jobToken is rejected.
				jobToken = deviceToken
			}
			credCtx := map[string]any{
				"authKind":           "oauth",
				"uid":                firstNonEmpty(ui.ID, ui.UserID, tok.UserID),
				"name":               ui.Name,
				"email":              ui.Email,
				"machineId":          machineID,
				"site":               site.id,
				"deviceToken":        deviceToken,
				"deviceRefreshToken": tok.RefreshToken,
			}
			if jobRefresh != "" {
				credCtxSet(credCtx, "refreshToken", jobRefresh)
			} else if tok.RefreshToken != "" {
				credCtx["refreshToken"] = tok.RefreshToken
			}
			if jobExpiresAt > 0 {
				credCtx["expiresAtMs"] = jobExpiresAt
			} else if ms := qoderExpiryMs(tok.ExpireTime, tok.ExpiresIn.String()); ms > 0 {
				credCtx["expiresAtMs"] = ms
			} else {
				credCtx["expiresAtMs"] = time.Now().Add(24 * time.Hour).UnixMilli()
			}
			return &oauthPollOutput{Credential: &oauthCredential{
				Value:   jobToken,
				BaseURL: firstNonEmpty(sessionDataString(sess, "apiHost"), site.apiHost),
				Context: credCtx,
			}}, nil
		},
	}
}

func credCtxSet(m map[string]any, k string, v any) { m[k] = v }

// qoderExpiryMs parses Qoder's expiry fields (epoch seconds/millis or RFC3339, expires_in in ms).
func qoderExpiryMs(expireTime json.RawMessage, expiresIn string) int64 {
	now := time.Now().UnixMilli()
	for _, raw := range []json.RawMessage{expireTime} {
		if len(raw) == 0 {
			continue
		}
		var num float64
		if json.Unmarshal(raw, &num) == nil && num > 0 {
			if num < 1e12 {
				return int64(num) * 1000
			}
			return int64(num)
		}
		var str string
		if json.Unmarshal(raw, &str) == nil && str != "" {
			if t, err := time.Parse(time.RFC3339, str); err == nil {
				return t.UnixMilli()
			}
			var n float64
			if json.Unmarshal([]byte(str), &n) == nil && n > 0 {
				if n < 1e12 {
					return int64(n) * 1000
				}
				return int64(n)
			}
		}
	}
	if expiresIn != "" && expiresIn != "null" {
		var n int64
		if _, err := fmt.Sscanf(expiresIn, "%d", &n); err == nil && n > 0 {
			return now + n
		}
	}
	return 0
}

func oauthDoGET(ctx context.Context, proxyURL, rawURL string, headers map[string]string) (int, []byte, error) {
	return oauthHTTPJSON(ctx, proxyURL, http.MethodGet, rawURL, headers, nil, nil)
}

// ── StepFun (StepCode CLI login) ─────────────────────────────────

type stepfunRegionCfg struct {
	platform string
	api      string
	profile  string
}

var stepfunRegions = map[string]stepfunRegionCfg{
	"cn":     {platform: "https://platform.stepfun.com", api: "https://api.stepfun.com/step_plan/v1", profile: "step_plan"},
	"global": {platform: "https://platform.stepfun.ai", api: "https://api.stepfun.ai/step_plan/v1", profile: "step_plan_oversea"},
}

func normalizeStepfunRegion(v string) (string, stepfunRegionCfg) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "global", "intl", "international", "oversea", "overseas", "ai":
		return "global", stepfunRegions["global"]
	default:
		return "cn", stepfunRegions["cn"]
	}
}

func newStepfunStrategy() *oauthStrategy {
	return &oauthStrategy{
		kind: oauthKindDevice,
		start: func(ctx context.Context, in oauthStartInput) (*oauthStartOutput, error) {
			region, cfg := normalizeStepfunRegion(in.Region)
			pollToken := randomHex(32)
			payload := map[string]any{
				"profile": cfg.profile,
				"origin":  cfg.platform,
				"client": map[string]string{
					"name":     "stepcode",
					"version":  "1.0.2",
					"platform": runtime.GOOS + "-" + runtime.GOARCH,
				},
			}
			status, raw, err := oauthHTTPJSON(ctx, in.ProxyURL, http.MethodPost, cfg.platform+"/api/stdhttp/v1/cli-login/init", map[string]string{"Authorization": "Bearer " + pollToken}, payload, nil)
			if err != nil {
				return nil, fmt.Errorf("无法连接 StepFun 授权服务: %w", err)
			}
			var out struct {
				Status          int    `json:"status"`
				Desc            string `json:"desc"`
				FlowID          string `json:"flow_id"`
				PollIntervalSec int    `json:"poll_interval_sec"`
				ExpiresAt       int64  `json:"expires_at"`
			}
			if status < 200 || status >= 300 || json.Unmarshal(raw, &out) != nil || out.FlowID == "" {
				return nil, fmt.Errorf("StepFun 登录初始化失败 (HTTP %d): %s", status, truncateStr(string(raw), 200))
			}
			if out.Status != 0 {
				return nil, fmt.Errorf("StepFun 登录被拒绝: %s", out.Desc)
			}
			interval := out.PollIntervalSec
			if interval < 1 {
				interval = 2
			}
			if interval > 60 {
				interval = 60
			}
			expires := int64(900)
			if out.ExpiresAt > 0 {
				expires = out.ExpiresAt - time.Now().Unix()
				if expires <= 0 {
					expires = 60
				}
			}
			return &oauthStartOutput{
				Kind:            oauthKindDevice,
				VerificationURL: cfg.platform + "/cli-login-remote?flow_id=" + url.QueryEscape(out.FlowID),
				DeviceCode:      out.FlowID,
				ExpiresInSec:    expires,
				IntervalSec:     interval,
				CallbackHint:    "browser_confirm",
				Data: map[string]any{
					"pollToken": pollToken,
					"region":    region,
					"platform":  cfg.platform,
				},
			}, nil
		},
		poll: func(ctx context.Context, sess *AuthFlowSession) (*oauthPollOutput, error) {
			platform := firstNonEmpty(sessionDataString(sess, "platform"), "https://platform.stepfun.com")
			pollToken := sessionDataString(sess, "pollToken")
			region := sessionDataString(sess, "region")
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			status, raw, err := oauthHTTPJSON(ctx, sess.proxyURL, http.MethodGet, platform+"/api/stdhttp/v1/cli-login/poll/"+url.PathEscape(sess.deviceCode), map[string]string{"Authorization": "Bearer " + pollToken}, nil, nil)
			if err != nil || status < 200 || status >= 300 {
				return &oauthPollOutput{Pending: true}, nil
			}
			var out struct {
				Status     int    `json:"status"`
				Desc       string `json:"desc"`
				State      string `json:"state"`
				Reason     string `json:"reason"`
				UID        string `json:"uid"`
				Credential struct {
					APIKey string `json:"api_key"`
					Login  struct {
						AccessToken  string `json:"access_token"`
						RefreshToken string `json:"refresh_token"`
						DeviceID     string `json:"device_id"`
						AppID        string `json:"app_id"`
						ExpiresIn    int64  `json:"expires_in"`
					} `json:"login"`
				} `json:"credential"`
			}
			if json.Unmarshal(raw, &out) != nil {
				return &oauthPollOutput{Pending: true}, nil
			}
			if out.Status != 0 {
				return &oauthPollOutput{ErrMsg: "StepFun 登录失败: " + out.Desc}, nil
			}
			switch out.State {
			case "pending", "":
				return &oauthPollOutput{Pending: true}, nil
			case "failed":
				msg := "StepFun 登录失败"
				if out.Reason == "denied" {
					msg = "浏览器中拒绝了 StepFun 授权"
				}
				return &oauthPollOutput{ErrMsg: msg}, nil
			}
			if out.Credential.APIKey == "" {
				return &oauthPollOutput{ErrMsg: "StepFun 登录未返回 api_key"}, nil
			}
			credCtx := map[string]any{
				"authKind": "oauth",
				"region":   region,
				"uid":      out.UID,
			}
			if out.Credential.Login.AccessToken != "" {
				credCtx["loginAccessToken"] = out.Credential.Login.AccessToken
				credCtx["loginRefreshToken"] = out.Credential.Login.RefreshToken
				credCtx["deviceId"] = out.Credential.Login.DeviceID
				credCtx["appId"] = out.Credential.Login.AppID
			}
			return &oauthPollOutput{Credential: &oauthCredential{
				Value:   out.Credential.APIKey,
				Context: credCtx,
			}}, nil
		},
	}
}

// ── Zcode (Z.ai / BigModel CLI OAuth) ───────────────────────────

func zcodeSiteFromRegion(region string) string {
	switch strings.ToLower(strings.TrimSpace(region)) {
	case "bigmodel", "cn", "zhipu":
		return "bigmodel"
	default:
		return "zai"
	}
}

func zcodeBizRoot(site string) string {
	if site == "bigmodel" {
		return "https://bigmodel.cn"
	}
	return "https://api.z.ai"
}

func zcodeAnthropicBase(site string) string {
	if site == "bigmodel" {
		return "https://open.bigmodel.cn/api/anthropic"
	}
	return "https://api.z.ai/api/anthropic"
}

// zcodeEnvelope decodes Z.ai's {code,msg,data} wrapper and returns data.
func zcodeEnvelope(status int, raw []byte) (map[string]any, error) {
	var env struct {
		Code json.RawMessage `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &env) != nil {
		if status >= 200 && status < 300 {
			return map[string]any{}, nil
		}
		return nil, fmt.Errorf("Zcode 请求失败 (HTTP %d)", status)
	}
	if status < 200 || status >= 300 {
		msg := env.Msg
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", status)
		}
		return nil, fmt.Errorf("Zcode 请求失败: %s", msg)
	}
	code := strings.Trim(string(env.Code), `"`)
	if code != "" && code != "0" && code != "200" && code != "null" {
		msg := env.Msg
		if msg == "" {
			msg = "code " + code
		}
		return nil, fmt.Errorf("Zcode 错误: %s", msg)
	}
	var data map[string]any
	if len(env.Data) > 0 && string(env.Data) != "null" {
		_ = json.Unmarshal(env.Data, &data)
	}
	if data == nil {
		data = map[string]any{}
	}
	return data, nil
}

func newZcodeStrategy() *oauthStrategy {
	return &oauthStrategy{
		kind: oauthKindDevice,
		start: func(ctx context.Context, in oauthStartInput) (*oauthStartOutput, error) {
			site := zcodeSiteFromRegion(in.Region)
			pollToken := randomHex(32)
			status, raw, err := oauthHTTPJSON(ctx, in.ProxyURL, http.MethodPost, "https://zcode.z.ai/api/v1/oauth/cli/init", map[string]string{
				"Authorization": "Bearer " + pollToken,
				"User-Agent":    "ZCode/3.16.3",
			}, map[string]string{"provider": site}, nil)
			if err != nil {
				return nil, fmt.Errorf("无法连接 Zcode 授权服务: %w", err)
			}
			data, err := zcodeEnvelope(status, raw)
			if err != nil {
				return nil, err
			}
			flowID, _ := data["flow_id"].(string)
			authURL, _ := data["authorize_url"].(string)
			if flowID == "" || authURL == "" {
				return nil, fmt.Errorf("Zcode 未返回登录页")
			}
			u, err := url.Parse(authURL)
			if err != nil || u.Scheme != "https" {
				return nil, fmt.Errorf("Zcode 登录页地址无效")
			}
			back := "https://zcode.z.ai/app/oauth/login?redirect=" + url.QueryEscape("zcode://oauth/callback") + "&app_version=3.16.3"
			if site == "bigmodel" {
				u.Query().Set("redirect", back)
			} else {
				u.Query().Set("redirect_uri", back)
			}
			q := u.Query()
			if site == "bigmodel" {
				q.Set("redirect", back)
			} else {
				q.Set("redirect_uri", back)
			}
			u.RawQuery = q.Encode()
			interval := 3
			if v, ok := data["poll_interval_sec"].(float64); ok && v >= 1 {
				interval = int(v)
			}
			expires := int64(300)
			if v, ok := data["expires_at"].(float64); ok && v > 0 {
				if d := int64(v) - time.Now().Unix(); d > 0 {
					expires = d
				}
			}
			return &oauthStartOutput{
				Kind:            oauthKindDevice,
				VerificationURL: u.String(),
				DeviceCode:      flowID,
				ExpiresInSec:    expires,
				IntervalSec:     interval,
				CallbackHint:    "browser_confirm",
				Data: map[string]any{
					"pollToken": pollToken,
					"site":      site,
				},
			}, nil
		},
		poll: func(ctx context.Context, sess *AuthFlowSession) (*oauthPollOutput, error) {
			site := firstNonEmpty(sessionDataString(sess, "site"), "zai")
			pollToken := sessionDataString(sess, "pollToken")
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			status, raw, err := oauthHTTPJSON(ctx, sess.proxyURL, http.MethodGet, "https://zcode.z.ai/api/v1/oauth/cli/poll/"+url.PathEscape(sess.deviceCode), map[string]string{
				"Authorization": "Bearer " + pollToken,
				"User-Agent":    "ZCode/3.16.3",
			}, nil, nil)
			if err != nil || status < 200 || status >= 300 {
				return &oauthPollOutput{Pending: true}, nil
			}
			data, err := zcodeEnvelope(status, raw)
			if err != nil {
				return &oauthPollOutput{Pending: true}, nil
			}
			st, _ := data["status"].(string)
			if st == "pending" || st == "" {
				return &oauthPollOutput{Pending: true}, nil
			}
			if st == "failed" {
				return &oauthPollOutput{ErrMsg: "Zcode 授权被拒绝"}, nil
			}
			if st != "ready" {
				return &oauthPollOutput{ErrMsg: "Zcode 授权返回未知状态: " + st}, nil
			}
			block, _ := data[site].(map[string]any)
			sessionToken, _ := block["access_token"].(string)
			if sessionToken == "" {
				sessionToken, _ = block["accessToken"].(string)
			}
			if sessionToken == "" {
				return &oauthPollOutput{ErrMsg: "Zcode 未返回登录 token"}, nil
			}
			jwt, _ := data["token"].(string)
			user, _ := data["user"].(map[string]any)
			email, _ := user["email"].(string)
			userID, _ := user["user_id"].(string)
			// Biz auth
			bizAuth := "Bearer " + sessionToken
			if site == "zai" {
				var loginData struct {
					AccessToken string `json:"access_token"`
				}
				st2, raw2, err2 := oauthHTTPJSON(ctx, sess.proxyURL, http.MethodPost, "https://api.z.ai/api/auth/z/login", map[string]string{"User-Agent": "ZCode/3.16.3"}, map[string]string{"token": sessionToken}, nil)
				if err2 == nil && st2 >= 200 && st2 < 300 {
					if d2, err := zcodeEnvelope(st2, raw2); err == nil {
						if b, _ := d2["access_token"].(string); b != "" {
							loginData.AccessToken = b
							bizAuth = "Bearer " + b
						}
					}
				}
			}
			apiKey, mintErr := mintZcodeKey(ctx, sess.proxyURL, site, bizAuth)
			base := zcodeAnthropicBase(site)
			credCtx := map[string]any{
				"authKind":  "oauth",
				"site":      site,
				"email":     email,
				"accountId": userID,
			}
			value := apiKey
			if apiKey == "" {
				if jwt == "" {
					if mintErr != nil {
						return &oauthPollOutput{ErrMsg: "Zcode 未返回可用凭证: " + mintErr.Error()}, nil
					}
					return &oauthPollOutput{ErrMsg: "Zcode 未返回可用凭证"}, nil
				}
				// Start Plan (credits channel): use Zcode session JWT
				value = jwt
				base = "https://zcode.z.ai/api/v1/zcode-plan/anthropic"
				credCtx["zcodeRoute"] = "start"
				credCtx["zcodeJwt"] = jwt
			}
			credCtx["base"] = base
			return &oauthPollOutput{Credential: &oauthCredential{
				Value:   value,
				BaseURL: base,
				Context: credCtx,
			}}, nil
		},
	}
}

func mintZcodeKey(ctx context.Context, proxyURL, site, bizAuth string) (string, error) {
	root := zcodeBizRoot(site)
	headers := map[string]string{"Authorization": bizAuth, "User-Agent": "ZCode/3.16.3"}
	status, raw, err := oauthHTTPJSON(ctx, proxyURL, http.MethodGet, root+"/api/biz/customer/getCustomerInfo", headers, nil, nil)
	if err != nil || status < 200 || status >= 300 {
		return "", fmt.Errorf("getCustomerInfo 失败 (HTTP %d)", status)
	}
	data, err := zcodeEnvelope(status, raw)
	if err != nil {
		return "", err
	}
	orgs, _ := data["organizations"].([]any)
	org, proj := "", ""
	for _, rawOrg := range orgs {
		o, _ := rawOrg.(map[string]any)
		if o == nil {
			continue
		}
		orgID, _ := o["organizationId"].(string)
		orgName, _ := o["organizationName"].(string)
		projects, _ := o["projects"].([]any)
		def := ""
		ids := []string{}
		for _, rawP := range projects {
			p, _ := rawP.(map[string]any)
			if p == nil {
				continue
			}
			pid, _ := p["projectId"].(string)
			if pid == "" || fmt.Sprint(p["projectType"]) == "2" {
				continue
			}
			ids = append(ids, pid)
			pname, _ := p["projectName"].(string)
			if def == "" && strings.Contains(pname, "默认项目") {
				def = pid
			}
		}
		if orgID == "" || len(ids) == 0 {
			continue
		}
		if def == "" {
			def = ids[0]
		}
		if org == "" || strings.Contains(orgName, "默认机构") {
			org, proj = orgID, def
			if strings.Contains(orgName, "默认机构") {
				break
			}
		}
	}
	if org == "" {
		return "", fmt.Errorf("账号没有可用项目")
	}
	keysURL := root + "/api/biz/v1/organization/" + url.PathEscape(org) + "/projects/" + url.PathEscape(proj) + "/api_keys"
	id := ""
	if st, raw, err := oauthHTTPJSON(ctx, proxyURL, http.MethodGet, keysURL, headers, nil, nil); err == nil && st >= 200 && st < 300 {
		if list, err := zcodeEnvelope(st, raw); err == nil {
			if arr, ok := list["api_keys"].([]any); ok {
				_ = arr
			}
		}
		// The response data may itself be an array; parse raw envelope directly.
		var env struct {
			Data []struct {
				Name   string `json:"name"`
				APIKey string `json:"apiKey"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &env) == nil {
			for _, k := range env.Data {
				if k.Name == "zcode-api-key" && strings.TrimSpace(k.APIKey) != "" {
					id = strings.TrimSpace(k.APIKey)
				}
			}
		}
	}
	if id == "" {
		st, raw, err := oauthHTTPJSON(ctx, proxyURL, http.MethodPost, keysURL, headers, map[string]string{"name": "zcode-api-key"}, nil)
		if err == nil && st >= 200 && st < 300 {
			if d, err := zcodeEnvelope(st, raw); err == nil {
				if v, _ := d["apiKey"].(string); v != "" {
					id = strings.TrimSpace(v)
				}
			}
		}
	}
	if id == "" {
		return "", fmt.Errorf("未创建 zcode-api-key")
	}
	st, raw, err := oauthHTTPJSON(ctx, proxyURL, http.MethodGet, keysURL+"/copy/"+url.PathEscape(id), headers, nil, nil)
	if err != nil || st < 200 || st >= 300 {
		return "", fmt.Errorf("读取 API key secret 失败 (HTTP %d)", st)
	}
	d, err := zcodeEnvelope(st, raw)
	if err != nil {
		return "", err
	}
	secret, _ := d["secretKey"].(string)
	if strings.TrimSpace(secret) == "" {
		return "", fmt.Errorf("未返回 API key secret")
	}
	return id + "." + strings.TrimSpace(secret), nil
}

// ── Factory (WorkOS device flow) ─────────────────────────────────

var factoryWorkOSBase = "https://api.workos.com/user_management"
var factoryAPIBase = "https://api.factory.ai"

func newFactoryStrategy() *oauthStrategy {
	const clientID = "client_01HNM792M5G5G1A2THWPXKFMXB"
	return &oauthStrategy{
		kind: oauthKindDevice,
		start: func(ctx context.Context, in oauthStartInput) (*oauthStartOutput, error) {
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			form := url.Values{"client_id": {clientID}}
			status, body, err := doDeviceForm(ctx, in.ProxyURL, factoryWorkOSBase+"/authorize/device", form, nil)
			if err != nil {
				return nil, fmt.Errorf("无法连接 Factory 授权服务: %w", err)
			}
			var dc struct {
				DeviceCode              string `json:"device_code"`
				UserCode                string `json:"user_code"`
				VerificationURI         string `json:"verification_uri"`
				VerificationURIComplete string `json:"verification_uri_complete"`
				Interval                int    `json:"interval"`
				ExpiresIn               int64  `json:"expires_in"`
			}
			if status < 200 || status >= 300 || json.Unmarshal(body, &dc) != nil || dc.DeviceCode == "" {
				return nil, fmt.Errorf("Factory 设备码响应无效 (HTTP %d): %s", status, truncateStr(string(body), 200))
			}
			return &oauthStartOutput{
				Kind:            oauthKindDevice,
				VerificationURL: firstNonEmpty(dc.VerificationURIComplete, dc.VerificationURI),
				UserCode:        dc.UserCode,
				DeviceCode:      dc.DeviceCode,
				ExpiresInSec:    positiveOr(dc.ExpiresIn, 900),
				IntervalSec:     maxInt(dc.Interval, 5),
				CallbackHint:    "browser_confirm",
			}, nil
		},
		poll: func(ctx context.Context, sess *AuthFlowSession) (*oauthPollOutput, error) {
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			form := url.Values{
				"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
				"device_code": {sess.deviceCode},
				"client_id":   {clientID},
			}
			status, body, err := doDeviceForm(ctx, sess.proxyURL, factoryWorkOSBase+"/authenticate", form, nil)
			if err != nil || status < 200 || status >= 300 {
				return &oauthPollOutput{Pending: true}, nil
			}
			var tok struct {
				AccessToken    string `json:"access_token"`
				RefreshToken   string `json:"refresh_token"`
				OrganizationID string `json:"organization_id"`
				User           struct {
					ID    string `json:"id"`
					Email string `json:"email"`
				} `json:"user"`
				Error       string `json:"error"`
				Description string `json:"error_description"`
			}
			if json.Unmarshal(body, &tok) != nil {
				return &oauthPollOutput{Pending: true}, nil
			}
			switch tok.Error {
			case "authorization_pending", "":
				if tok.AccessToken == "" {
					return &oauthPollOutput{Pending: true}, nil
				}
			case "slow_down":
				return &oauthPollOutput{Pending: true, SlowDown: true}, nil
			case "expired_token":
				return &oauthPollOutput{ErrMsg: "Factory 授权已过期，请重试"}, nil
			case "access_denied":
				return &oauthPollOutput{ErrMsg: "Factory 授权被拒绝"}, nil
			default:
				return &oauthPollOutput{ErrMsg: "Factory 授权失败: " + tok.Error + " " + tok.Description}, nil
			}
			// whoami (best effort)
			var who struct {
				OrgID  string `json:"orgId"`
				Email  string `json:"email"`
				UserID string `json:"userId"`
				Region string `json:"region"`
			}
			_, whoRaw, _ := oauthHTTPJSON(ctx, sess.proxyURL, http.MethodGet, factoryAPIBase+"/api/cli/whoami", map[string]string{
				"Authorization":             "Bearer " + tok.AccessToken,
				"x-factory-whoami-extended": "true",
				"x-factory-client":          "cli",
				"x-client-version":          "0.229.0",
				"user-agent":                "factory-cli/0.229.0",
			}, nil, nil)
			_ = json.Unmarshal(whoRaw, &who)
			credCtx := map[string]any{
				"authKind": "oauth",
			}
			if tok.RefreshToken != "" {
				credCtx["refreshToken"] = tok.RefreshToken
			}
			if who.OrgID != "" {
				credCtx["organizationId"] = who.OrgID
			}
			if tok.OrganizationID != "" {
				credCtx["workosOrgId"] = tok.OrganizationID
			}
			credCtx["accountId"] = firstNonEmpty(who.UserID, tok.User.ID)
			credCtx["email"] = firstNonEmpty(who.Email, tok.User.Email)
			if who.Region != "" {
				credCtx["region"] = who.Region
			}
			if ms := decodeJWTExpMs(tok.AccessToken); ms > 0 {
				credCtx["expiresAtMs"] = ms
			}
			return &oauthPollOutput{Credential: &oauthCredential{
				Value:   tok.AccessToken,
				Context: credCtx,
			}}, nil
		},
	}
}

func firstRaw(a, b json.RawMessage) json.RawMessage {
	if len(a) > 0 && string(a) != "null" && string(a) != "\"\"" {
		return a
	}
	return b
}
