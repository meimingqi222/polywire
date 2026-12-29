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

	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
)

func init() {
	for _, id := range []string{"claude", "codex", "gemini", "xai", "omp-pass"} {
		if _, ok := pkceConfigForPlugin(id); !ok {
			continue
		}
		registerOAuthStrategy([]string{id}, newPKCEDynamicStrategy(id))
	}
	registerOAuthStrategy([]string{"dimagent"}, newPKCEStrategy(dimagentPKCEConfig(), exchangeDimagent))
	registerOAuthStrategy([]string{"meoo"}, newPKCEStrategy(meooPKCEConfig(), exchangeMeoo))
	registerOAuthStrategy([]string{"raccoon"}, newRaccoonStrategy())
}

// newPKCEDynamicStrategy resolves the provider config on each login start so
// environment-provided OAuth client credentials (e.g. GEMINI_OAUTH_CLIENT_ID)
// take effect without rebuilding or re-registering the strategy.
func newPKCEDynamicStrategy(pluginID string) *oauthStrategy {
	return &oauthStrategy{
		kind: oauthKindPKCE,
		start: func(ctx context.Context, in oauthStartInput) (*oauthStartOutput, error) {
			cfg, ok := pkceConfigForPlugin(pluginID)
			if !ok {
				return nil, fmt.Errorf("不支持的 OAuth 登录类型: %s", pluginID)
			}
			return newPKCEStrategy(cfg, nil).start(ctx, in)
		},
		exchange: func(ctx context.Context, sess *AuthFlowSession, in oauthExchangeInput) (*oauthCredential, error) {
			return exchangePKCEDefault(ctx, sess, in.Code)
		},
	}
}

func dimagentPKCEConfig() pkceProviderConfig {
	return pkceProviderConfig{
		AuthorizeURL: "https://dimagent.cn/oauth/authorize",
		TokenURL:     "https://dimagent.cn/oauth/token",
		ClientID:     "f025fda6d5014fd2b6d4aba45cd8b2b6",
		RedirectURI:  "http://localhost:54321/auth/callback",
		Scopes:       "openid profile email market.read remote:delegate",
		ExtraParams: url.Values{
			"source": {"app"},
		},
		CallbackHint: "auto_loopback",
	}
}

func meooPKCEConfig() pkceProviderConfig {
	return pkceProviderConfig{
		AuthorizeURL: "https://meoo.com/oauth/authorize",
		TokenURL:     "https://meoo.com/oauth/token",
		ClientID:     "meoo_app_tdWlRbpvAxN1EjmZ8XICxdTh",
		RedirectURI:  "http://127.0.0.1:14556/oauth/callback",
		Scopes:       "cli.compat",
		CallbackHint: "auto_loopback",
	}
}

// newPKCEStrategy builds a data-driven PKCE strategy. optional exchangeHook overrides the default
// authorization-code exchange for providers with non-standard token endpoints or post-login steps.
func newPKCEStrategy(cfg pkceProviderConfig, exchangeHook func(ctx context.Context, sess *AuthFlowSession, code string) (*oauthCredential, error)) *oauthStrategy {
	return &oauthStrategy{
		kind: oauthKindPKCE,
		start: func(ctx context.Context, in oauthStartInput) (*oauthStartOutput, error) {
			c := cfg
			resolveDiscovery(ctx, &c, in.ProxyURL)
			if c.ClientID == "" {
				if in.PluginID == "gemini" {
					return nil, fmt.Errorf("Gemini OAuth 未配置 client_id，请设置环境变量 GEMINI_OAUTH_CLIENT_ID / GEMINI_OAUTH_CLIENT_SECRET")
				}
				return nil, fmt.Errorf("%s OAuth 未配置 client_id", in.PluginID)
			}
			verifier, challenge := generatePKCE()
			state := randomHex(12)
			authURL := buildPKCEAuthorizeURL(c, challenge, state)
			return &oauthStartOutput{
				Kind:         oauthKindPKCE,
				AuthorizeURL: authURL,
				State:        state,
				RedirectURI:  c.RedirectURI,
				CallbackHint: c.CallbackHint,
				ExpiresInSec: 900,
				Data: map[string]any{
					"codeVerifier": verifier,
					"tokenURL":     c.TokenURL,
					"clientID":     c.ClientID,
					"clientSecret": c.ClientSecret,
					"useJSON":      c.UseJSON,
				},
			}, nil
		},
		exchange: func(ctx context.Context, sess *AuthFlowSession, in oauthExchangeInput) (*oauthCredential, error) {
			if exchangeHook != nil {
				return exchangeHook(ctx, sess, in.Code)
			}
			return exchangePKCEDefault(ctx, sess, in.Code)
		},
	}
}

// exchangePKCEDefault performs the standard OAuth2 authorization_code exchange using session config.
func exchangePKCEDefault(ctx context.Context, sess *AuthFlowSession, code string) (*oauthCredential, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	tokenURL := firstNonEmpty(sess.tokenURL, sessionDataString(sess, "tokenURL"))
	clientID := firstNonEmpty(sess.clientID, sessionDataString(sess, "clientID"))
	clientSecret := firstNonEmpty(sess.clientSecret, sessionDataString(sess, "clientSecret"))
	if tokenURL == "" || clientID == "" {
		return nil, fmt.Errorf("OAuth 配置不完整")
	}
	var tok *httpx.OAuthTokenResponse
	var err error
	if cfg, ok := pkceConfigForPlugin(sess.PluginID); ok && cfg.UseJSON {
		tok, err = httpx.PostOAuthJSON(ctx, tokenURL, sess.proxyURL, map[string]any{
			"grant_type":    "authorization_code",
			"code":          code,
			"state":         sess.state,
			"client_id":     clientID,
			"redirect_uri":  sess.redirectURI,
			"code_verifier": sess.codeVerifier,
		})
	} else {
		f := url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {code},
			"redirect_uri":  {sess.redirectURI},
			"client_id":     {clientID},
			"code_verifier": {sess.codeVerifier},
		}
		if clientSecret != "" {
			f.Set("client_secret", clientSecret)
		}
		tok, err = httpx.PostOAuthForm(ctx, tokenURL, sess.proxyURL, f)
	}
	if err != nil {
		return nil, fmt.Errorf("Token 兑换失败：%w", err)
	}
	credCtx := map[string]any{"authKind": "oauth"}
	if tok.RefreshToken != "" {
		credCtx["refreshToken"] = tok.RefreshToken
	}
	if tok.ExpiresIn > 0 {
		credCtx["expiresAtMs"] = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).UnixMilli()
	}
	if clientID != "" {
		credCtx["clientId"] = clientID
	}
	if clientSecret != "" {
		credCtx["clientSecret"] = clientSecret
	}
	if tokenURL != "" {
		credCtx["tokenUrl"] = tokenURL
		credCtx["tokenEndpoint"] = tokenURL
	}
	// Extract identity claims from access token and (when present) id_token.
	for _, rawToken := range []string{tok.AccessToken, tok.IDToken} {
		if rawToken == "" {
			continue
		}
		claims := decodeJWTPayload(rawToken)
		if email, ok := claims["email"].(string); ok && email != "" {
			credCtx["email"] = email
		}
		if name, ok := claims["name"].(string); ok && name != "" {
			credCtx["name"] = name
		}
		if nick, ok := claims["nickname"].(string); ok && nick != "" {
			credCtx["nickname"] = nick
		}
		if user, ok := claims["preferred_username"].(string); ok && user != "" {
			credCtx["username"] = user
		}
		if authClaim, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
			if v, ok := authClaim["chatgpt_account_id"].(string); ok && v != "" {
				credCtx["accountId"] = v
			}
			if v, ok := authClaim["chatgpt_plan_type"].(string); ok && v != "" {
				credCtx["plan"] = v
			}
		}
	}
	return &oauthCredential{
		Value:   tok.AccessToken,
		BaseURL: sess.baseURL,
		Context: credCtx,
	}, nil
}

// exchangeDimagent completes DimAgent's PKCE token exchange and maps JWT identity claims.
func exchangeDimagent(ctx context.Context, sess *AuthFlowSession, code string) (*oauthCredential, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	f := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {firstNonEmpty(sess.redirectURI, "http://localhost:54321/auth/callback")},
		"client_id":     {"f025fda6d5014fd2b6d4aba45cd8b2b6"},
		"code_verifier": {sess.codeVerifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://dimagent.cn/oauth/token", strings.NewReader(f.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", "DimAgent-Desktop")
	req.Header.Set("HTTP-Referer", "https://dimagent.com/")
	req.Header.Set("x-title", "DimAgent")
	client, err := httpx.ClientForProxy(sess.proxyURL)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("DimAgent token 请求失败 (HTTP %d): %s", resp.StatusCode, truncateStr(string(body), 200))
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if json.Unmarshal(body, &tok) != nil || tok.AccessToken == "" {
		return nil, fmt.Errorf("DimAgent 未返回 access_token")
	}
	credCtx := map[string]any{"authKind": "oauth"}
	if tok.RefreshToken != "" {
		credCtx["refreshToken"] = tok.RefreshToken
	}
	expiresIn := tok.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 7 * 24 * 3600
	}
	credCtx["expiresAtMs"] = time.Now().Add(time.Duration(expiresIn) * time.Second).UnixMilli()
	for _, raw := range []string{tok.AccessToken, tok.IDToken} {
		claims := decodeJWTPayload(raw)
		for k, dst := range map[string]string{"sub": "accountId", "account_id": "accountId", "email": "email", "nickname": "name", "name": "name"} {
			if v, ok := claims[k].(string); ok && v != "" {
				if _, exists := credCtx[dst]; !exists {
					credCtx[dst] = v
				}
			}
		}
	}
	return &oauthCredential{
		Value:   tok.AccessToken,
		BaseURL: "https://dimagent.cn/v1",
		Context: credCtx,
	}, nil
}

// exchangeMeoo completes Meoo's PKCE exchange and resolves the user's default project service AK.
func exchangeMeoo(ctx context.Context, sess *AuthFlowSession, code string) (*oauthCredential, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	f := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {firstNonEmpty(sess.redirectURI, "http://127.0.0.1:14556/oauth/callback")},
		"code_verifier": {sess.codeVerifier},
		"client_id":     {"meoo_app_tdWlRbpvAxN1EjmZ8XICxdTh"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://meoo.com/oauth/token", strings.NewReader(f.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	client, err := httpx.ClientForProxy(sess.proxyURL)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Meoo token 请求失败 (HTTP %d): %s", resp.StatusCode, truncateStr(string(body), 200))
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		OpenID       string `json:"openid"`
	}
	if json.Unmarshal(body, &tok) != nil || tok.AccessToken == "" {
		return nil, fmt.Errorf("Meoo 未返回 access_token")
	}
	credCtx := map[string]any{"authKind": "oauth"}
	if tok.RefreshToken != "" {
		credCtx["refreshToken"] = tok.RefreshToken
	}
	expiresIn := tok.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	credCtx["expiresAtMs"] = time.Now().Add(time.Duration(expiresIn) * time.Second).UnixMilli()
	if tok.OpenID != "" {
		credCtx["openid"] = tok.OpenID
	}
	// Best-effort project resolution (account identity -> project -> service AK)
	if proj, ak, uid := resolveMeooProjectBestEffort(ctx, tok.AccessToken, sess.proxyURL); proj != "" {
		credCtx["projectUrlId"] = proj
		if ak != "" {
			credCtx["serviceAk"] = ak
		}
		if uid != "" {
			credCtx["oauthAccountId"] = uid + ":" + proj
		}
	}
	return &oauthCredential{
		Value:   tok.AccessToken,
		BaseURL: "https://api.meoo.host/meoo-ai/compatible-mode/v1",
		Context: credCtx,
	}, nil
}

func resolveMeooProjectBestEffort(ctx context.Context, access, proxyURL string) (projectURLID, serviceAk, userID string) {
	control := "https://meoo.com/open/v1/cli-compat"
	headers := map[string]string{
		"Authorization":      "Bearer " + access,
		"x-meoo-client":      "cli",
		"x-meoo-cli-version": "0.5.6",
	}
	var identity struct {
		Data struct {
			ProjectURLID  string `json:"project_url_id"`
			ProjectURLId2 string `json:"projectUrlId"`
			UserID        string `json:"user_id"`
		} `json:"data"`
	}
	if code, _, _ := oauthHTTPJSON(ctx, proxyURL, http.MethodGet, control+"/account/identity", headers, nil, &identity); code == 200 {
		projectURLID = firstNonEmpty(identity.Data.ProjectURLID, identity.Data.ProjectURLId2)
		userID = identity.Data.UserID
	}
	if projectURLID == "" {
		var projects struct {
			Data struct {
				List []struct {
					URLID  string `json:"url_id"`
					URLId2 string `json:"urlId"`
				} `json:"list"`
				Items []struct {
					URLID  string `json:"url_id"`
					URLId2 string `json:"urlId"`
				} `json:"items"`
			} `json:"data"`
		}
		if code, _, _ := oauthHTTPJSON(ctx, proxyURL, http.MethodGet, control+"/projects?page_size=50", headers, nil, &projects); code == 200 {
			if len(projects.Data.List) == 1 {
				projectURLID = firstNonEmpty(projects.Data.List[0].URLID, projects.Data.List[0].URLId2)
			} else if len(projects.Data.Items) == 1 {
				projectURLID = firstNonEmpty(projects.Data.Items[0].URLID, projects.Data.Items[0].URLId2)
			}
		}
	}
	if projectURLID != "" {
		var env struct {
			Data struct {
				Key      string `json:"meooProjectApiKey"`
				Instance struct {
					Key string `json:"meooProjectApiKey"`
				} `json:"instance"`
			} `json:"data"`
		}
		if code, _, _ := oauthHTTPJSON(ctx, proxyURL, http.MethodGet, control+"/projects/"+url.PathEscape(projectURLID)+"/cloud/environment", headers, nil, &env); code == 200 {
			serviceAk = firstNonEmpty(env.Data.Key, env.Data.Instance.Key)
		}
	}
	return projectURLID, serviceAk, userID
}

// newRaccoonStrategy implements SenseTime Raccoon OAuth (GET callback with state+code, then code exchange).
func newRaccoonStrategy() *oauthStrategy {
	const redirectURI = "http://127.0.0.1:59657/auth/callback"
	return &oauthStrategy{
		kind: oauthKindPKCE,
		start: func(ctx context.Context, in oauthStartInput) (*oauthStartOutput, error) {
			state := randomHex(32)
			q := url.Values{
				"login_source":     {"desktop"},
				"appname":          {"办公小浣熊客户端"},
				"state":            {state},
				"desktop_callback": {"loopback"},
				"redirect":         {redirectURI},
			}
			return &oauthStartOutput{
				Kind:         oauthKindPKCE,
				AuthorizeURL: "https://xiaohuanxiong.com/code/authorize?" + q.Encode(),
				State:        state,
				RedirectURI:  redirectURI,
				CallbackHint: "auto_loopback",
				ExpiresInSec: 900,
			}, nil
		},
		exchange: func(ctx context.Context, sess *AuthFlowSession, in oauthExchangeInput) (*oauthCredential, error) {
			code := in.Code
			if u, err := url.Parse(in.CallbackURL); err == nil && u.Query().Get("code") != "" {
				code = u.Query().Get("code")
				if st := u.Query().Get("state"); st != "" && sess.state != "" && st != sess.state {
					return nil, fmt.Errorf("授权状态（state）不匹配，请使用最新打开的授权页重试")
				}
			}
			if code == "" {
				return nil, fmt.Errorf("缺少授权码")
			}
			ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			var env struct {
				Code int `json:"code"`
				Data struct {
					AccessToken  string `json:"access_token"`
					RefreshToken string `json:"refresh_token"`
				} `json:"data"`
			}
			status, raw, err := oauthHTTPJSON(ctx, sess.proxyURL, http.MethodPost, "https://xiaohuanxiong.com/api/web/auth/v1/login_with_authorization_code", map[string]string{"Content-Type": "application/json"}, map[string]string{"authorization_code": code}, &env)
			if err != nil || status < 200 || status >= 300 || env.Data.AccessToken == "" {
				return nil, fmt.Errorf("Raccoon 授权失败 (HTTP %d): %s", status, truncateStr(string(raw), 200))
			}
			credCtx := map[string]any{"authKind": "oauth"}
			if env.Data.RefreshToken != "" {
				credCtx["refreshToken"] = env.Data.RefreshToken
			}
			claims := decodeJWTPayload(env.Data.AccessToken)
			if exp, ok := claims["exp"].(float64); ok && exp > 0 {
				credCtx["expiresAtMs"] = int64(exp) * 1000
			}
			if sub, ok := claims["sub"].(string); ok && sub != "" {
				credCtx["accountId"] = sub
			}
			return &oauthCredential{
				Value:   env.Data.AccessToken,
				BaseURL: "https://xiaohuanxiong.com/api/web/llm/v2",
				Context: credCtx,
			}, nil
		},
	}
}

// decodeJWTExpMs returns exp in ms from a JWT if present.
func decodeJWTExpMs(jwt string) int64 {
	claims := decodeJWTPayload(jwt)
	if claims == nil {
		return 0
	}
	if exp, ok := claims["exp"].(float64); ok && exp > 0 {
		return int64(exp) * 1000
	}
	return 0
}
