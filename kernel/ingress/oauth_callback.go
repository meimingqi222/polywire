package ingress

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/plugins/builtin/httpx"
)

func init() {
	registerOAuthStrategy([]string{"commandcode-plan"}, newCommandCodeStrategy())
	registerOAuthStrategy([]string{"zed"}, newZedStrategy())
}

// ── Command Code Plan (Studio POSTs {apiKey,...} to loopback) ────

var commandCodeAPIBase = "https://api.commandcode.ai"

func newCommandCodeStrategy() *oauthStrategy {
	const redirectURI = "http://127.0.0.1:59654/callback"
	return &oauthStrategy{
		kind: oauthKindLoopbackPost,
		start: func(ctx context.Context, in oauthStartInput) (*oauthStartOutput, error) {
			state := randomHex(16)
			q := url.Values{
				"callback": {redirectURI},
				"state":    {state},
				"mode":     {"redirect"},
			}
			authURL := "https://commandcode.ai/studio/auth/cli?" + q.Encode()
			return &oauthStartOutput{
				Kind:            oauthKindLoopbackPost,
				AuthorizeURL:    authURL,
				VerificationURL: authURL,
				State:           state,
				RedirectURI:     redirectURI,
				CallbackHint:    "loopback_post",
				ExpiresInSec:    900,
			}, nil
		},
		exchange: func(ctx context.Context, sess *AuthFlowSession, in oauthExchangeInput) (*oauthCredential, error) {
			payload := strings.TrimSpace(in.RawBody)
			if payload == "" && strings.HasPrefix(strings.TrimSpace(in.Code), "{") {
				payload = strings.TrimSpace(in.Code)
			}
			if payload == "" {
				return nil, fmt.Errorf("未收到 Command Code 授权数据")
			}
			var body struct {
				APIKey   string `json:"apiKey"`
				State    string `json:"state"`
				UserID   string `json:"userId"`
				UserName string `json:"userName"`
				KeyName  string `json:"keyName"`
			}
			if json.Unmarshal([]byte(payload), &body) != nil || body.APIKey == "" {
				return nil, fmt.Errorf("Command Code 授权数据缺少 apiKey")
			}
			gotState := strings.TrimSpace(body.State)
			if gotState == "" && in.CallbackURL != "" {
				if u, err := url.Parse(in.CallbackURL); err == nil {
					gotState = strings.TrimSpace(u.Query().Get("state"))
				}
			}
			if sess.state != "" && gotState != sess.state {
				return nil, fmt.Errorf("授权状态（state）缺失或不匹配，请使用最新打开的授权页重试")
			}
			credCtx := map[string]any{"authKind": "oauth", "accountId": body.UserID, "name": body.UserName}
			// whoami (best effort; freshly minted keys may briefly 500)
			var who struct {
				User struct {
					UserName string `json:"userName"`
					Name     string `json:"name"`
					Email    string `json:"email"`
					ID       string `json:"id"`
				} `json:"user"`
			}
			for attempt := 0; attempt < 2; attempt++ {
				st, raw, err := oauthHTTPJSON(ctx, sess.proxyURL, http.MethodGet, commandCodeAPIBase+"/alpha/whoami", map[string]string{
					"Authorization": "Bearer " + body.APIKey,
					"x-api-key":     body.APIKey,
				}, nil, nil)
				if err == nil && st >= 200 && st < 300 && json.Unmarshal(raw, &who) == nil {
					if who.User.Email != "" {
						credCtx["email"] = who.User.Email
					}
					if who.User.ID != "" {
						credCtx["accountId"] = who.User.ID
					}
					credCtx["name"] = firstNonEmpty(who.User.UserName, who.User.Name, body.UserName)
					break
				}
				time.Sleep(800 * time.Millisecond)
			}
			return &oauthCredential{Value: body.APIKey, Context: credCtx}, nil
		},
	}
}

// ── Zed (RSA + loopback native app sign-in) ─────────────────────

func newZedStrategy() *oauthStrategy {
	const (
		port        = "59655"
		redirectURI = "http://127.0.0.1:" + port + "/callback"
	)
	return &oauthStrategy{
		kind: oauthKindPKCE,
		start: func(ctx context.Context, in oauthStartInput) (*oauthStartOutput, error) {
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				return nil, fmt.Errorf("生成 Zed 登录密钥失败: %w", err)
			}
			// Zed expects PKCS#1 DER public key base64url.
			pkcs1DER := x509.MarshalPKCS1PublicKey(&key.PublicKey)
			pubB64 := base64.RawURLEncoding.EncodeToString(pkcs1DER)
			systemID := httpx.NewUUIDv4()
			privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
			q := url.Values{
				"native_app_port":       {port},
				"native_app_public_key": {pubB64},
				"system_id":             {systemID},
			}
			return &oauthStartOutput{
				Kind:         oauthKindPKCE,
				AuthorizeURL: "https://zed.dev/native_app_signin?" + q.Encode(),
				RedirectURI:  redirectURI,
				CallbackHint: "auto_loopback",
				ExpiresInSec: 900,
				Data: map[string]any{
					"privateKey": privPEM,
					"systemId":   systemID,
				},
			}, nil
		},
		exchange: func(ctx context.Context, sess *AuthFlowSession, in oauthExchangeInput) (*oauthCredential, error) {
			callback := strings.TrimSpace(in.CallbackURL)
			if callback == "" && strings.Contains(in.Code, "://") {
				callback = strings.TrimSpace(in.Code)
			}
			u, err := url.Parse(callback)
			if err != nil {
				return nil, fmt.Errorf("Zed 回调地址无效")
			}
			q := u.Query()
			if errCode := q.Get("error"); errCode != "" {
				return nil, fmt.Errorf("Zed 授权被拒绝：%s", errCode)
			}
			uid := q.Get("user_id")
			cipherText := q.Get("access_token")
			if uid == "" || cipherText == "" {
				return nil, fmt.Errorf("Zed 回调缺少 user_id 或 access_token")
			}
			privPEM := sessionDataString(sess, "privateKey")
			accessToken, err := decryptZedToken(privPEM, cipherText)
			if err != nil {
				return nil, err
			}
			systemID := sessionDataString(sess, "systemId")
			var me struct {
				User struct {
					GithubLogin string `json:"github_login"`
					Username    string `json:"username"`
					Name        string `json:"name"`
				} `json:"user"`
				Organizations []struct {
					ID string `json:"id"`
				} `json:"organizations"`
				DefaultOrgID string `json:"default_organization_id"`
			}
			_, raw, _ := oauthHTTPJSON(ctx, sess.proxyURL, http.MethodGet, "https://cloud.zed.dev/client/users/me", map[string]string{
				"Authorization":   uid + " " + accessToken,
				"x-zed-system-id": systemID,
				"user-agent":      zedUserAgent(),
			}, nil, nil)
			_ = json.Unmarshal(raw, &me)
			org := ""
			for _, o := range me.Organizations {
				if me.DefaultOrgID != "" && o.ID == me.DefaultOrgID {
					org = o.ID
					break
				}
				if org == "" {
					org = o.ID
				}
			}
			if org == "" {
				org = me.DefaultOrgID
			}
			credCtx := map[string]any{
				"authKind":  "oauth",
				"zedUserId": uid,
				"systemId":  systemID,
				"accountId": uid,
			}
			if org != "" {
				credCtx["organizationId"] = org
			}
			if name := firstNonEmpty(me.User.GithubLogin, me.User.Username, me.User.Name); name != "" {
				credCtx["name"] = name
			}
			return &oauthCredential{Value: accessToken, Context: credCtx}, nil
		},
	}
}

func decryptZedToken(privateKeyPEM, ciphertext string) (string, error) {
	block, _ := pem.Decode([]byte(privateKeyPEM))
	if block == nil {
		return "", fmt.Errorf("Zed 登录私钥无效")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		if k2, err2 := x509.ParsePKCS8PrivateKey(block.Bytes); err2 == nil {
			key, err = k2.(*rsa.PrivateKey), nil
		}
	}
	if err != nil || key == nil {
		return "", fmt.Errorf("Zed 登录私钥解析失败")
	}
	ct, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(ciphertext, "="))
	if err != nil {
		if ct2, err2 := base64.URLEncoding.DecodeString(ciphertext); err2 == nil {
			ct = ct2
		} else {
			return "", fmt.Errorf("Zed access token 不是有效的 base64")
		}
	}
	if plain, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, key, ct, nil); err == nil {
		return string(plain), nil
	}
	if plain, err := rsa.DecryptPKCS1v15(rand.Reader, key, ct); err == nil {
		return string(plain), nil
	}
	return "", fmt.Errorf("Zed access token 解密失败")
}

func zedUserAgent() string {
	osName := "linux"
	switch runtime.GOOS {
	case "darwin":
		osName = "macos"
	case "windows":
		osName = "windows"
	}
	arch := "x86_64"
	if runtime.GOARCH == "arm64" {
		arch = "aarch64"
	}
	return "Zed/1.23.0 (" + osName + "; " + arch + ")"
}
