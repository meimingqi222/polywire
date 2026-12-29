package routing

import (
	"net/http"

	"github.com/meimingqi222/polywire/kernel/store"
	"strings"
	"testing"
)

func target(conn, cred string, connPriority, connWeight, credPriority, credWeight int) RouteTarget {
	return RouteTarget{
		ConnectionID:       conn,
		ConnectionName:     conn,
		Protocol:           "openai-compatible",
		CredentialID:       cred,
		PublicModelID:      "m",
		UpstreamModelID:    "m",
		Endpoint:           "chat",
		ConnectionPriority: connPriority,
		ConnectionWeight:   connWeight,
		CredentialPriority: credPriority,
		CredentialWeight:   credWeight,
	}
}

func firstLane(plan SelectionPlan) string {
	if len(plan.Targets) == 0 {
		return ""
	}
	return LaneAuthKey(plan.Targets[0].ConnectionID, plan.Targets[0].CredentialID)
}

func TestExtractSessionIDsPrefersStableIDsAndIgnoresRequestID(t *testing.T) {
	body := []byte(`{"metadata":{"user_id":"user_account_session_abc123"},"messages":[{"role":"user","content":"hello"}]}`)
	h := http.Header{}
	h.Set("X-Client-Request-Id", "unique-per-request")
	h.Set("X-Session-Id", "header-session")
	ids := ExtractSessionIDs(h, body)
	if ids.PrimaryID != "abc123" {
		t.Fatalf("metadata user_id suffix should win, got %q", ids.PrimaryID)
	}
	if ids.TurnKey == "" {
		t.Fatal("expected turn key")
	}

	ids = ExtractSessionIDs(h, []byte(`{"prompt_cache_key":"cache-key","messages":[{"role":"user","content":"hello"}]}`))
	if ids.PrimaryID != "header-session" {
		t.Fatalf("explicit session headers should win over body keys, got %q", ids.PrimaryID)
	}
	h.Del("X-Session-Id")
	ids = ExtractSessionIDs(h, []byte(`{"prompt_cache_key":"cache-key","messages":[{"role":"user","content":"hello"}]}`))
	if ids.PrimaryID != "cache-key" {
		t.Fatalf("prompt_cache_key should be used when no explicit header exists, got %q", ids.PrimaryID)
	}

	ids = ExtractSessionIDs(h, []byte(`{"messages":[{"role":"user","content":"hello"}]}`))
	if ids.PrimaryID == "unique-per-request" {
		t.Fatal("x-client-request-id must not be used as a session key")
	}
	if !strings.HasPrefix(ids.PrimaryID, "polywire:conv:") {
		t.Fatalf("expected conversation hash fallback, got %q", ids.PrimaryID)
	}
}

func TestSessionAffinityBeatsRoundRobinWithinSameTier(t *testing.T) {
	ResetSelectionStateForTest()
	targets := []RouteTarget{
		target("conn-a", "cred-a", 10, 1, 0, 1),
		target("conn-b", "cred-b", 10, 1, 0, 1),
	}
	aff := NewAffinityStore()
	cfg := DefaultSettings()
	cfg.Strategy = StrategyRoundRobin
	in := AffinityInput{SessionID: "s1", Scope: "m"}
	first := PrepareTargets(targets, nil, cfg, aff, in)
	if !first.AffinityOn {
		t.Fatal("affinity should be enabled")
	}
	chosen := firstLane(first)
	aff.Set(first.CacheKey, first.SessionKey, chosen, "m", "", first.SessionTtlMs)
	for i := 0; i < 6; i++ {
		plan := PrepareTargets(targets, nil, cfg, aff, in)
		if got := firstLane(plan); got != chosen {
			t.Fatalf("round %d left affinity lane %q for %q", i, chosen, got)
		}
		if !plan.BoundHit {
			t.Fatal("expected affinity cache hit")
		}
	}
}

func TestWeightedRoundRobinUsesConnectionWeights(t *testing.T) {
	ResetSelectionStateForTest()
	targets := []RouteTarget{
		target("conn-a", "cred-a", 10, 3, 0, 1),
		target("conn-b", "cred-b", 10, 1, 0, 1),
	}
	cfg := DefaultSettings()
	cfg.Strategy = StrategyRoundRobin
	cfg.SessionAffinity = false
	counts := map[string]int{}
	for i := 0; i < 8; i++ {
		plan := PrepareTargets(targets, nil, cfg, NewAffinityStore(), AffinityInput{Scope: "m"})
		counts[firstLane(plan)]++
	}
	if counts["conn-a::cred-a"] != 6 || counts["conn-b::cred-b"] != 2 {
		t.Fatalf("expected 6/2 weighted distribution, got %#v", counts)
	}
}

func TestAffinityDoesNotOverrideHigherPriorityTier(t *testing.T) {
	ResetSelectionStateForTest()
	preferred := target("conn-low-priority-number", "cred-a", 1, 1, 0, 1)
	bound := target("conn-high-priority-number", "cred-b", 10, 99, 0, 99)
	targets := []RouteTarget{preferred, bound}
	aff := NewAffinityStore()
	cfg := DefaultSettings()
	cfg.Strategy = StrategyRoundRobin
	in := AffinityInput{SessionID: "s1", Scope: "m"}
	aff.Set(SessionCacheKey("s1", "m", "any", ""), SessionAffinityKey("s1", ""), LaneAuthKey(bound.ConnectionID, bound.CredentialID), "m", "", cfg.SessionAffinityTtlMs)
	plan := PrepareTargets(targets, nil, cfg, aff, in)
	if got, want := firstLane(plan), LaneAuthKey(preferred.ConnectionID, preferred.CredentialID); got != want {
		t.Fatalf("affinity must not cross priority tiers: got %q want %q", got, want)
	}
}

func TestQuotaStrategyPrefersLessUsedAllowance(t *testing.T) {
	used10, used95 := 0.10, 0.95
	total := 1.0
	mkCred := func(used float64) store.ApiCredential {
		return store.ApiCredential{Quota: &store.QuotaSnapshot{Allowance: &store.QuotaAllowance{
			State:   "known",
			Windows: []store.QuotaWindow{{ID: "main", Used: &used, Total: &total, Unit: "percent"}},
		}}}
	}
	targets := []RouteTarget{
		target("conn-busy", "cred-busy", 10, 1, 0, 1),
		target("conn-free", "cred-free", 10, 1, 0, 1),
	}
	creds := map[string]store.ApiCredential{
		"conn-busy::cred-busy": mkCred(used95),
		"conn-free::cred-free": mkCred(used10),
	}
	cfg := DefaultSettings()
	cfg.SessionAffinity = false
	plan := PrepareTargets(targets, creds, cfg, NewAffinityStore(), AffinityInput{Scope: "m"})
	if got := firstLane(plan); got != "conn-free::cred-free" {
		t.Fatalf("quota strategy should prefer the less-used lane, got %q", got)
	}
}

func TestConnectionMetadataOverridesApplyOnlyWhenTopTierAgrees(t *testing.T) {
	targets := []RouteTarget{
		target("conn-a", "cred-a", 10, 1, 0, 1),
		target("conn-b", "cred-b", 10, 1, 0, 1),
	}
	conns := []store.ProviderConnection{
		{ID: "conn-a", Metadata: map[string]any{"routingStrategy": StrategyRoundRobin, "affinity": AffinityOff}},
		{ID: "conn-b", Metadata: map[string]any{"routingStrategy": StrategyRoundRobin, "affinity": AffinityOff}},
	}
	cfg := ApplyConnectionOverrides(DefaultSettings(), targets, conns)
	if cfg.Strategy != StrategyRoundRobin || cfg.Affinity != AffinityOff {
		t.Fatalf("agreed connection overrides should win: %+v", cfg)
	}
	conns[1].Metadata["routingStrategy"] = StrategyFillFirst
	cfg = ApplyConnectionOverrides(DefaultSettings(), targets, conns)
	if cfg.Strategy != DefaultSettings().Strategy {
		t.Fatalf("mixed connection overrides should fall back to global: %+v", cfg)
	}
}

func TestAffinityDoesNotSkipEarlierRoutingGroupModel(t *testing.T) {
	firstModel := target("conn-a", "cred-a", 10, 1, 0, 1)
	secondModel := target("conn-b", "cred-b", 10, 99, 0, 99)
	secondModel.GroupOrder = 1
	targets := []RouteTarget{firstModel, secondModel}
	aff := NewAffinityStore()
	cfg := DefaultSettings()
	cacheKey := SessionCacheKey("s1", "group/g1", "any", "")
	aff.Set(cacheKey, SessionAffinityKey("s1", ""), LaneAuthKey(secondModel.ConnectionID, secondModel.CredentialID), "group/g1", "", cfg.SessionAffinityTtlMs)
	plan := PrepareTargets(targets, nil, cfg, aff, AffinityInput{SessionID: "s1", Scope: "group/g1"})
	if got := firstLane(plan); got != LaneAuthKey(firstModel.ConnectionID, firstModel.CredentialID) {
		t.Fatalf("affinity must not skip an earlier priority-chain model, got %q", got)
	}
}

func TestAffinityKeysStayBoundedForUntrustedLongInputs(t *testing.T) {
	long := strings.Repeat("x", 1<<20)
	cacheKey := SessionCacheKey(long, long, "any", long)
	sessionKey := SessionAffinityKey(long, long)
	if len(cacheKey) > 32 || len(sessionKey) > 32 {
		t.Fatalf("affinity keys must be fixed-size, got %d/%d bytes", len(cacheKey), len(sessionKey))
	}
	if cacheKey != SessionCacheKey(long, long, "any", long) || sessionKey != SessionAffinityKey(long, long) {
		t.Fatal("affinity keys must remain deterministic")
	}
}

func TestTurnHashStillChangesAfterLongPrefix(t *testing.T) {
	padding := strings.Repeat("a", 5000)
	bodyFor := func(latest string) []byte {
		return []byte(`{"messages":[{"role":"user","content":"` + padding + `"},{"role":"assistant","content":"ok"},{"role":"user","content":"` + latest + `"}]}`)
	}
	first := ExtractSessionIDs(nil, bodyFor("first question"))
	second := ExtractSessionIDs(nil, bodyFor("second question"))
	if first.TurnKey == "" || second.TurnKey == "" {
		t.Fatal("expected turn keys")
	}
	if first.TurnKey == second.TurnKey {
		t.Fatal("turn key must change when the latest user turn changes beyond the truncated prefix")
	}
}

func TestAffinityDoesNotCrossCredentialPriority(t *testing.T) {
	preferred := target("conn-a", "cred-preferred", 10, 1, 0, 1)
	lower := target("conn-a", "cred-lower", 10, 99, 5, 99)
	targets := []RouteTarget{preferred, lower}
	aff := NewAffinityStore()
	cfg := DefaultSettings()
	cacheKey := SessionCacheKey("s1", "m", "any", "")
	aff.Set(cacheKey, SessionAffinityKey("s1", ""), LaneAuthKey(lower.ConnectionID, lower.CredentialID), "m", "", cfg.SessionAffinityTtlMs)
	plan := PrepareTargets(targets, nil, cfg, aff, AffinityInput{SessionID: "s1", Scope: "m"})
	if got := firstLane(plan); got != LaneAuthKey(preferred.ConnectionID, preferred.CredentialID) {
		t.Fatalf("affinity must not bypass credential priority, got %q", got)
	}
}

func TestFailoverDoesNotPutLaneFallbackBeforeOtherPreferredRoutes(t *testing.T) {
	aNative := target("conn-a", "cred-a", 10, 1, 0, 1)
	bNative := target("conn-b", "cred-b", 10, 1, 0, 1)
	aTranslated := target("conn-a", "cred-a", 10, 1, 0, 1)
	aTranslated.Endpoint = "responses"
	aTranslated.IsTranslated = true
	aTranslated.TranslationOrder = 1
	bTranslated := target("conn-b", "cred-b", 10, 1, 0, 1)
	bTranslated.Endpoint = "responses"
	bTranslated.IsTranslated = true
	bTranslated.TranslationOrder = 1
	targets := []RouteTarget{aNative, bNative, aTranslated, bTranslated}

	aff := NewAffinityStore()
	cfg := DefaultSettings()
	cacheKey := SessionCacheKey("s1", "m", "any", "")
	aff.Set(cacheKey, SessionAffinityKey("s1", ""), "conn-b::cred-b", "m", "", cfg.SessionAffinityTtlMs)
	plan := PrepareTargets(targets, nil, cfg, aff, AffinityInput{SessionID: "s1", Scope: "m"})
	got := make([]string, 0, len(plan.Targets))
	for _, target := range plan.Targets {
		got = append(got, LaneAuthKey(target.ConnectionID, target.CredentialID)+"/"+target.Endpoint)
	}
	want := []string{"conn-b::cred-b/chat", "conn-a::cred-a/chat", "conn-a::cred-a/responses", "conn-b::cred-b/responses"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("wrong failover order\n got: %v\nwant: %v", got, want)
	}
}

func TestCacheEvidenceIsScopedToSessionEntry(t *testing.T) {
	aff := NewAffinityStore()
	cfg := DefaultSettings()
	key1 := SessionCacheKey("s1", "m", "any", "")
	key2 := SessionCacheKey("s2", "m", "any", "")
	auth := "conn-a::cred-a"
	aff.Set(key1, SessionAffinityKey("s1", ""), auth, "m", "", cfg.SessionAffinityTtlMs)
	aff.Set(key2, SessionAffinityKey("s2", ""), auth, "m", "", cfg.SessionAffinityTtlMs)
	aff.NoteCacheRead(key1, auth, 2048)
	if got := aff.entries[key1].LastCacheRead; got != 2048 {
		t.Fatalf("expected cache evidence on first session, got %d", got)
	}
	if got := aff.entries[key2].LastCacheRead; got != 0 {
		t.Fatalf("cache evidence leaked to another session: %d", got)
	}
}

func TestResponsesContinuationBindingSurvivesAffinityOff(t *testing.T) {
	preferred := target("conn-a", "cred-a", 10, 1, 0, 1)
	bound := target("conn-b", "cred-b", 10, 1, 0, 1)
	targets := []RouteTarget{preferred, bound}
	aff := NewAffinityStore()
	sessionID := ResponseContinuationSessionID("resp_123")
	aff.Set(
		SessionCacheKey(sessionID, "responses", "any", ""),
		SessionAffinityKey(sessionID, ""),
		"conn-b::cred-b",
		"responses",
		"",
		DefaultSettings().SessionAffinityTtlMs,
	)
	cfg := DefaultSettings()
	cfg.SessionAffinity = false
	cfg.Affinity = AffinityOff
	plan := PrepareTargets(targets, nil, cfg, aff, AffinityInput{SessionID: sessionID, Scope: "m"})
	if got := firstLane(plan); got != "conn-b::cred-b" {
		t.Fatalf("exact continuation must keep its upstream even when optional affinity is off, got %q", got)
	}
}

func TestExtractSessionIDsUsesPreviousResponseAsExactContinuation(t *testing.T) {
	ids := ExtractSessionIDs(nil, []byte(`{"previous_response_id":"resp_123","input":"hello"}`))
	if ids.PrimaryID != "responses:resp_123" {
		t.Fatalf("expected exact continuation session, got %q", ids.PrimaryID)
	}
}

func TestExtractSessionIDsHashesStringResponsesInput(t *testing.T) {
	ids := ExtractSessionIDs(nil, []byte(`{"input":"hello responses"}`))
	if !strings.HasPrefix(ids.PrimaryID, "polywire:conv:") {
		t.Fatalf("expected string input conversation hash, got %q", ids.PrimaryID)
	}
	if ids.TurnKey == "" {
		t.Fatal("expected string input turn key")
	}
}

func TestExtractSessionIDsUsesMetadataUserIDForms(t *testing.T) {
	ids := ExtractSessionIDs(nil, []byte(`{"metadata":{"user_id":"{\"session_id\":\"json-session\"}"},"messages":[{"role":"user","content":"hello"}]}`))
	if ids.PrimaryID != "json-session" {
		t.Fatalf("expected JSON metadata session, got %q", ids.PrimaryID)
	}
	ids = ExtractSessionIDs(nil, []byte(`{"metadata":{"user_id":"plain-user"},"messages":[{"role":"user","content":"hello"}]}`))
	if ids.PrimaryID != "plain-user" {
		t.Fatalf("expected plain metadata user id, got %q", ids.PrimaryID)
	}
}
