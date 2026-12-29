package httpx

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
)

type clientPool struct {
	mu            sync.RWMutex
	defaultClient *http.Client
	byProxy       map[string]*http.Client
}

var sharedPool = &clientPool{
	defaultClient: &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        256,
			MaxIdleConnsPerHost: 64,
			IdleConnTimeout:     90 * time.Second,
		},
	},
	byProxy: make(map[string]*http.Client),
}

// ClientForProxy returns a pooled HTTP client configured for proxyURL (or the shared direct client).
func ClientForProxy(proxyURL string) (*http.Client, error) {
	proxyURL = strings.TrimSpace(proxyURL)
	if proxyURL == "" {
		return sharedPool.defaultClient, nil
	}
	sharedPool.mu.RLock()
	if c, ok := sharedPool.byProxy[proxyURL]; ok {
		sharedPool.mu.RUnlock()
		return c, nil
	}
	sharedPool.mu.RUnlock()

	parsed, err := url.Parse(proxyURL)
	if err != nil {
		return nil, fmt.Errorf("invalid proxyUrl %q: %w", proxyURL, err)
	}
	c := &http.Client{
		Transport: &http.Transport{
			Proxy:               http.ProxyURL(parsed),
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 32,
			IdleConnTimeout:     90 * time.Second,
		},
	}
	sharedPool.mu.Lock()
	sharedPool.byProxy[proxyURL] = c
	sharedPool.mu.Unlock()
	return c, nil
}

// JoinV1URL joins baseURL and suffix, ensuring a single /v1 segment when appropriate.
func JoinV1URL(baseURL, suffix string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if suffix == "" {
		return base
	}
	if !strings.HasPrefix(suffix, "/") {
		suffix = "/" + suffix
	}
	if strings.HasSuffix(base, "/v1") || strings.HasSuffix(base, "/v1beta") {
		return base + suffix
	}
	if strings.HasPrefix(suffix, "/v1/") || strings.HasPrefix(suffix, "/v1beta/") {
		return base + suffix
	}
	return base + "/v1" + suffix
}

// JoinRawURL joins baseURL and suffix directly without injecting /v1.
func JoinRawURL(baseURL, suffix string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if suffix == "" {
		return base
	}
	if !strings.HasPrefix(suffix, "/") {
		suffix = "/" + suffix
	}
	return base + suffix
}

// ApplyBaseHeaders applies JSON content-type, custom connection headers, and credential auth headers.
func ApplyBaseHeaders(dst http.Header, conn store.ProviderConnection, cred store.ApiCredential) {
	dst.Set("Content-Type", "application/json")
	for k, v := range conn.Headers {
		dst.Set(k, v)
	}
	if cred.Value != "" {
		if cred.AuthMode == store.AuthModeHeader {
			name := cred.HeaderName
			if name == "" {
				name = "x-api-key"
			}
			dst.Set(name, cred.Value)
		} else {
			dst.Set("Authorization", "Bearer "+cred.Value)
		}
	}
}

// ParseRetryAfterMs parses Retry-After (either numeric delta-seconds or RFC 7231 HTTP-date)
// into positive milliseconds, returning 0 when absent or already in the past.
func ParseRetryAfterMs(header string) int64 {
	trimmed := strings.TrimSpace(header)
	if trimmed == "" {
		return 0
	}
	if secs, err := strconv.Atoi(trimmed); err == nil {
		if secs > 0 {
			return int64(secs) * 1000
		}
		return 0
	}
	if t, err := http.ParseTime(trimmed); err == nil {
		if d := time.Until(t); d > 0 {
			return d.Milliseconds()
		}
	}
	return 0
}

// DoJSONOrSSE executes req through the proxy-aware client pool and returns either a buffered JSON
// response or an open SSE stream body, translating non-2xx responses into *pluginbus.UpstreamError.
func DoJSONOrSSE(ctx context.Context, providerName string, req *http.Request, proxyURL string, expectStream bool) (*pluginbus.InvokeResponse, error) {
	client, err := ClientForProxy(proxyURL)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		return nil, &pluginbus.UpstreamError{
			StatusCode:   resp.StatusCode,
			Body:         string(b),
			Provider:     providerName,
			RetryAfterMs: ParseRetryAfterMs(resp.Header.Get("Retry-After")),
		}
	}
	ct := resp.Header.Get("Content-Type")
	isStream := expectStream && strings.Contains(strings.ToLower(ct), "text/event-stream")
	if isStream {
		return &pluginbus.InvokeResponse{
			StatusCode:  resp.StatusCode,
			ContentType: ct,
			Headers:     resp.Header.Clone(),
			Stream:      true,
			StreamBody:  resp.Body,
		}, nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return &pluginbus.InvokeResponse{
		StatusCode:  resp.StatusCode,
		ContentType: ct,
		Headers:     resp.Header.Clone(),
		Stream:      false,
		Body:        body,
	}, nil
}

// OAuthTokenResponse models standard OAuth 2.0 token refresh responses.
type OAuthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	IDToken      string `json:"id_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresIn    int64  `json:"expires_in,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
}

// PostOAuthForm posts an application/x-www-form-urlencoded OAuth token request.
func PostOAuthForm(ctx context.Context, tokenURL, proxyURL string, form url.Values) (*OAuthTokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	return doOAuthRequest(req, proxyURL)
}

// PostOAuthJSON posts an application/json OAuth token request.
func PostOAuthJSON(ctx context.Context, tokenURL, proxyURL string, payload any) (*OAuthTokenResponse, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	return doOAuthRequest(req, proxyURL)
}

func doOAuthRequest(req *http.Request, proxyURL string) (*OAuthTokenResponse, error) {
	client, err := ClientForProxy(proxyURL)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("oauth refresh HTTP %d: %s", resp.StatusCode, string(body))
	}
	var out OAuthTokenResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode oauth refresh response: %w", err)
	}
	if out.AccessToken == "" {
		return nil, fmt.Errorf("oauth refresh response missing access_token")
	}
	return &out, nil
}

// BuildOAuthAuthPatch converts an OAuthTokenResponse into an atomic AuthPatch.
func BuildOAuthAuthPatch(tok *OAuthTokenResponse) *pluginbus.AuthPatch {
	access := tok.AccessToken
	ready := store.StatusReady
	patch := &pluginbus.AuthPatch{
		CredentialValue: &access,
		Status:          &ready,
		ContextPatch:    map[string]any{},
	}
	if tok.RefreshToken != "" {
		patch.ContextPatch["refreshToken"] = tok.RefreshToken
	}
	if tok.ExpiresIn > 0 {
		exp := time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).UnixMilli()
		patch.ExpiresAtMs = &exp
	}
	return patch
}

// MapString returns the first non-empty string value for any of keys in m.
func MapString(m map[string]any, keys ...string) string {
	if len(m) == 0 {
		return ""
	}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// SettingsBool reads connection.Metadata["settings"][key] (or top-level connection.Metadata[key]) as bool.
func SettingsBool(conn store.ProviderConnection, key string) bool {
	if len(conn.Metadata) == 0 {
		return false
	}
	if settings, ok := conn.Metadata["settings"].(map[string]any); ok {
		if b, ok := settings[key].(bool); ok {
			return b
		}
	}
	if b, ok := conn.Metadata[key].(bool); ok {
		return b
	}
	return false
}

// SettingsString reads connection.Metadata["settings"][key] (or top-level connection.Metadata[key]) as string.
func SettingsString(conn store.ProviderConnection, keys ...string) string {
	if len(conn.Metadata) == 0 {
		return ""
	}
	if settings, ok := conn.Metadata["settings"].(map[string]any); ok {
		if s := MapString(settings, keys...); s != "" {
			return s
		}
	}
	return MapString(conn.Metadata, keys...)
}

// NewUUIDv4 generates a random RFC 4122 v4 UUID string without external dependencies.
func NewUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	return string(out[:])
}
