package kimi

import (
	"testing"

	"github.com/meimingqi222/polywire/kernel/store"
)

func TestKimiRegionBaseURL(t *testing.T) {
	if got := APIBaseURLForRegion(""); got != DefaultAPIBaseURL {
		t.Fatalf("default base = %q, want %q", got, DefaultAPIBaseURL)
	}
	if got := APIBaseURLForRegion("cn"); got != DefaultAPIBaseURL {
		t.Fatalf("cn base = %q, want %q", got, DefaultAPIBaseURL)
	}
	if got := APIBaseURLForRegion("global"); got != DefaultGlobalAPIBaseURL {
		t.Fatalf("global base = %q, want %q", got, DefaultGlobalAPIBaseURL)
	}
	if got := APIBaseURLForRegion("intl"); got != DefaultGlobalAPIBaseURL {
		t.Fatalf("intl base = %q, want %q", got, DefaultGlobalAPIBaseURL)
	}
	conn := store.ProviderConnection{Metadata: map[string]any{"settings": map[string]any{"region": "global"}}}
	if got := ResolveBaseURL(conn, store.ApiCredential{}); got != DefaultGlobalAPIBaseURL {
		t.Fatalf("settings global base = %q, want %q", got, DefaultGlobalAPIBaseURL)
	}
	if got := ResolveBaseURL(store.ProviderConnection{}, store.ApiCredential{Context: map[string]any{"region": "global"}}); got != DefaultGlobalAPIBaseURL {
		t.Fatalf("credential global base = %q, want %q", got, DefaultGlobalAPIBaseURL)
	}
	if got := ResolveBaseURL(store.ProviderConnection{BaseURL: "https://custom.example/coding"}, store.ApiCredential{}); got != "https://custom.example/coding" {
		t.Fatalf("explicit base = %q", got)
	}
}
