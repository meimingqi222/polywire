package pluginbus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/proto/dialect"
)

// RuntimeTrack identifies whether a plugin executes natively in-process or via UDS out-of-process.
type RuntimeTrack string

const (
	TrackBuiltin   RuntimeTrack = "builtin"
	TrackOutOfProc RuntimeTrack = "external_uds"
)

// AuthFlowSpec describes a login/creation workflow rendered dynamically by the Manifest-driven UI.
type AuthFlowSpec struct {
	Type       string         `json:"type"` // "api_key" | "oauth_pkce" | "oauth_callback" | "device_flow" | "web_qr" | "bundle_import"
	Label      string         `json:"label"`
	FormSchema map[string]any `json:"formSchema,omitempty"`
}

// ActionSpec describes a plugin-specific control-plane action (e.g. claim plan, campaign action).
type ActionSpec struct {
	Name        string         `json:"name"`
	Label       string         `json:"label"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
}

// CredentialSchema declares exportable/required credential context keys for safe import/export.
type CredentialSchema struct {
	PrimaryField        string   `json:"primaryField,omitempty"`
	ContextKeys         []string `json:"contextKeys,omitempty"`
	RequiredContextKeys []string `json:"requiredContextKeys,omitempty"`
}

// PluginManifest is the single pure-data source of truth describing a plugin for routing and UI.
type PluginManifest struct {
	ID               string           `json:"id"`
	Version          string           `json:"version"`
	DisplayName      string           `json:"displayName"`
	Category         string           `json:"category"` // "compatible" | "official" | "domestic" | "community" | "external"
	Icon             string           `json:"icon,omitempty"`
	Track            RuntimeTrack     `json:"track"`
	Protocols        []string         `json:"protocols"`
	Features         []string         `json:"features,omitempty"`
	AuthFlows        []AuthFlowSpec   `json:"authFlows,omitempty"`
	CredentialSchema CredentialSchema `json:"credentialSchema,omitempty"`
	Actions          []ActionSpec     `json:"actions,omitempty"`
}

// InvokeRequest carries one upstream inference call across Track 1 or Track 2.
type InvokeRequest struct {
	Endpoint         string
	UpstreamModelID  string
	Stream           bool
	Body             []byte
	ForwardedHeaders http.Header
	Connection       store.ProviderConnection
	Credential       store.ApiCredential
}

// InvokeResponse carries either a whole JSON body or a live streaming HTTP/SSE body.
type InvokeResponse struct {
	StatusCode  int
	ContentType string
	Headers     http.Header
	Stream      bool
	Body        []byte        // populated when Stream == false
	StreamBody  io.ReadCloser // populated when Stream == true; caller must Close()
}

// UpstreamError represents a non-2xx upstream HTTP/protocol error with retryability classification.
type UpstreamError struct {
	StatusCode   int
	Body         string
	Provider     string
	RetryAfterMs int64
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("upstream %s error (status %d): %s", e.Provider, e.StatusCode, e.Body)
}

// AuthPatch is a concurrency-safe delta returned by AuthCapability.RefreshAuth.
type AuthPatch = store.CredentialAuthPatch

// TransportCapability handles native endpoint invocation and protocol traits.
type TransportCapability interface {
	SupportedEndpoints() []string
	TranslationTraits() dialect.TranslationTraits
	Dialect() dialect.Dialect
	Invoke(ctx context.Context, req *InvokeRequest) (*InvokeResponse, error)
}

// AuthCapability handles OAuth/login flows and delta credential refresh.
type AuthCapability interface {
	RefreshAuth(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*AuthPatch, error)
}

// CatalogCapability handles model discovery and static fallback catalogs.
type CatalogCapability interface {
	DiscoverModels(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) ([]store.ModelMapping, error)
	FallbackModels() []store.ModelMapping
}

// QuotaCapability fetches standardized QuotaAllowance snapshots.
type QuotaCapability interface {
	FetchQuota(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.QuotaSnapshot, error)
}

// AccountCapability is an optional capability implemented directly by provider plugins
// (type-asserted from ProviderPlugin) to report the signed-in account identity and plan.
type AccountCapability interface {
	FetchAccount(ctx context.Context, conn store.ProviderConnection, cred store.ApiCredential) (*store.AccountInfo, error)
}

// AccountOf returns the plugin's AccountCapability, or nil when it does not implement one.
func AccountOf(p ProviderPlugin) AccountCapability {
	if a, ok := p.(AccountCapability); ok {
		return a
	}
	return nil
}

// HooksCapability provides private admission pacing, model-scoped cooldowns, and custom actions.
type HooksCapability interface {
	Admit(ctx context.Context, conn store.ProviderConnection) error
	ExecuteAction(ctx context.Context, conn store.ProviderConnection, action string, params json.RawMessage) (json.RawMessage, error)
}

// ProviderPlugin is the orthogonal 6-dimension plugin contract implemented identically
// by both Track 1 (compile-time native Go) and Track 2 (out-of-process UDS) plugins.
type ProviderPlugin interface {
	Manifest() PluginManifest
	Transport() TransportCapability
	Auth() AuthCapability
	Catalog() CatalogCapability
	Quota() QuotaCapability
	Hooks() HooksCapability
}
