package routing

import (
	"sort"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
)

// RouteTarget is the flattened dispatch candidate: (connection, credential, model, endpoint).
type RouteTarget struct {
	ConnectionID       string
	ConnectionName     string
	Protocol           string
	CredentialID       string
	PublicModelID      string
	UpstreamModelID    string
	Endpoint           string
	ConnectionPriority int
	ConnectionWeight   int
	CredentialPriority int
	CredentialWeight   int
	SupportedEfforts   []string
	IsWildcard         bool
	IsTranslated       bool
	TranslationOrder   int // Lower is preferred when multiple translated endpoints exist on one connection
	GroupOrder         int // Routing-group candidate chain position; 0 for direct model calls
}

// endpointFallbackOrder defines cross-wire translation priority matching copilot-api's resolveEndpoints.
func endpointFallbackOrder(requested string) []string {
	switch requested {
	case "chat":
		return []string{"chat", "responses", "messages", "gemini"}
	case "messages":
		return []string{"messages", "chat", "responses", "gemini"}
	case "responses":
		return []string{"responses", "chat", "messages", "gemini"}
	case "gemini":
		return []string{"gemini", "chat", "messages", "responses"}
	default:
		return []string{requested}
	}
}

type matchedConnection struct {
	conn       store.ProviderConnection
	supported  map[string]bool
	mappings   []store.ModelMapping
	isWildcard bool
}

// matchEnabledConnections applies the model/endpoint matching rules shared by target
// construction and no-route diagnostics.
func matchEnabledConnections(
	conns []store.ProviderConnection,
	bus *pluginbus.Registry,
	modelID string,
	order []string,
) []matchedConnection {
	var matched []matchedConnection
	for _, conn := range conns {
		if !conn.Enabled {
			continue
		}
		plugin, ok := bus.ByProtocol(conn.Protocol)
		if !ok || plugin.Transport() == nil {
			continue
		}
		supportedSet := make(map[string]bool)
		for _, ep := range plugin.Transport().SupportedEndpoints() {
			supportedSet[ep] = true
		}

		// Strip optional connection prefix when matching
		matchModel := modelID
		if conn.ModelPrefix != "" {
			prefix := strings.TrimSuffix(conn.ModelPrefix, "/") + "/"
			if strings.HasPrefix(modelID, prefix) {
				matchModel = strings.TrimPrefix(modelID, prefix)
			} else {
				continue
			}
		}

		var matchedMappings []store.ModelMapping
		isWildcard := false
		if len(conn.Models) == 0 {
			isWildcard = true
			var eps []string
			for _, ep := range order {
				if supportedSet[ep] {
					eps = append(eps, ep)
				}
			}
			matchedMappings = []store.ModelMapping{{
				PublicID:   matchModel,
				UpstreamID: matchModel,
				Endpoints:  eps,
				Enabled:    true,
			}}
		} else {
			// Prefer the canonical public ID over alias matches so diagnostics and
			// metrics report the model the caller actually asked for.
			var exact, aliases []store.ModelMapping
			for _, m := range conn.Models {
				if !m.MatchesModel(matchModel) {
					continue
				}
				if m.PublicID == matchModel {
					exact = append(exact, m)
				} else {
					aliases = append(aliases, m)
				}
			}
			matchedMappings = append(exact, aliases...)
		}
		if len(matchedMappings) == 0 {
			continue
		}
		matched = append(matched, matchedConnection{
			conn:       conn,
			supported:  supportedSet,
			mappings:   matchedMappings,
			isWildcard: isWildcard,
		})
	}
	return matched
}

func mappingEndpoint(mapping store.ModelMapping, supported map[string]bool, order []string) string {
	for _, ep := range order {
		if !supported[ep] {
			continue
		}
		for _, mep := range mapping.Endpoints {
			if mep == ep {
				return ep
			}
		}
	}
	return ""
}

// BuildAndRankTargets constructs and ranks all eligible RouteTargets for (modelID, requestedEndpoint)
// strictly following the layered selection hierarchy:
//  1. Dedicated mappings beat wildcard connections
//  2. Only healthy/available credentials at nowMs
//  3. Explicit connectionPriority (lower value = higher priority) beats native-vs-translated
//  4. Within equal connectionPriority, native endpoint beats translated endpoint
//  5. Within equal translated tier, fallback order (e.g. Chat prefers Responses before Messages)
//  6. Credential priority and weight
func BuildAndRankTargets(
	conns []store.ProviderConnection,
	bus *pluginbus.Registry,
	modelID string,
	requestedEndpoint string,
	nowMs int64,
) []RouteTarget {
	if nowMs == 0 {
		nowMs = time.Now().UnixMilli()
	}
	order := endpointFallbackOrder(requestedEndpoint)
	orderRank := make(map[string]int, len(order))
	for i, ep := range order {
		orderRank[ep] = i
	}

	var dedicated, wildcards []RouteTarget

	for _, mc := range matchEnabledConnections(conns, bus, modelID, order) {
		for _, cred := range mc.conn.Credentials {
			if !cred.IsAvailable(nowMs) {
				continue
			}
			for _, mapping := range mc.mappings {
				mappingEps := make(map[string]bool, len(mapping.Endpoints))
				for _, ep := range mapping.Endpoints {
					mappingEps[ep] = true
				}
				for _, ep := range order {
					if !mc.supported[ep] || !mappingEps[ep] {
						continue
					}
					t := RouteTarget{
						ConnectionID:       mc.conn.ID,
						ConnectionName:     mc.conn.Name,
						Protocol:           mc.conn.Protocol,
						CredentialID:       cred.ID,
						PublicModelID:      mapping.PublicID,
						UpstreamModelID:    mapping.UpstreamID,
						Endpoint:           ep,
						ConnectionPriority: mc.conn.Priority,
						ConnectionWeight:   mc.conn.Weight,
						CredentialPriority: cred.Priority,
						CredentialWeight:   cred.Weight,
						SupportedEfforts:   mapping.Efforts,
						IsWildcard:         mc.isWildcard,
						IsTranslated:       ep != requestedEndpoint,
						TranslationOrder:   orderRank[ep],
					}
					if mc.isWildcard {
						wildcards = append(wildcards, t)
					} else {
						dedicated = append(dedicated, t)
					}
				}
			}
		}
	}

	sortTargets := func(list []RouteTarget) {
		sort.SliceStable(list, func(i, j int) bool {
			a, b := list[i], list[j]
			if a.ConnectionPriority != b.ConnectionPriority {
				return a.ConnectionPriority < b.ConnectionPriority
			}
			if a.IsTranslated != b.IsTranslated {
				return !a.IsTranslated
			}
			if a.TranslationOrder != b.TranslationOrder {
				return a.TranslationOrder < b.TranslationOrder
			}
			if a.CredentialPriority != b.CredentialPriority {
				return a.CredentialPriority < b.CredentialPriority
			}
			if a.ConnectionWeight != b.ConnectionWeight {
				return a.ConnectionWeight > b.ConnectionWeight
			}
			if a.CredentialWeight != b.CredentialWeight {
				return a.CredentialWeight > b.CredentialWeight
			}
			return a.ConnectionID < b.ConnectionID
		})
	}

	sortTargets(dedicated)
	sortTargets(wildcards)
	// Dedicated candidates always come before wildcard fallbacks
	return append(dedicated, wildcards...)
}

// UnavailableCredential describes one matching route whose credential cannot serve at nowMs.
type UnavailableCredential struct {
	ConnectionID    string
	ConnectionName  string
	Protocol        string
	CredentialID    string
	CredentialLabel string
	Status          store.CredentialStatus
	Enabled         bool
	CooldownUntil   int64
	LastError       string
	LastErrorStatus int
	PublicModelID   string
	UpstreamModelID string
	Endpoint        string
}

// RouteDiagnosis explains why BuildAndRankTargets produced no usable targets.
type RouteDiagnosis struct {
	// ModelMatched is true when at least one enabled connection exposes the requested
	// model/endpoint pair, even if every matching credential is unavailable.
	ModelMatched bool
	Unavailable  []UnavailableCredential
}

// DiagnoseUnavailable inspects connections matching (modelID, requestedEndpoint) and
// reports credentials that cannot currently serve. Dispatch uses it to distinguish a
// genuine 404 (model/endpoint not configured) from temporary 429/503 conditions such
// as rate-limit cooldown, quota exhaustion, or auth backoff.
func DiagnoseUnavailable(
	conns []store.ProviderConnection,
	bus *pluginbus.Registry,
	modelID string,
	requestedEndpoint string,
	nowMs int64,
) RouteDiagnosis {
	if nowMs == 0 {
		nowMs = time.Now().UnixMilli()
	}
	order := endpointFallbackOrder(requestedEndpoint)
	var diag RouteDiagnosis
	seen := make(map[string]bool)
	for _, mc := range matchEnabledConnections(conns, bus, modelID, order) {
		for _, mapping := range mc.mappings {
			ep := mappingEndpoint(mapping, mc.supported, order)
			if ep == "" {
				continue
			}
			diag.ModelMatched = true
			if len(mc.conn.Credentials) == 0 {
				key := mc.conn.ID + "::<no-credentials>"
				if !seen[key] {
					seen[key] = true
					diag.Unavailable = append(diag.Unavailable, UnavailableCredential{
						ConnectionID:    mc.conn.ID,
						ConnectionName:  mc.conn.Name,
						Protocol:        mc.conn.Protocol,
						Status:          store.CredentialStatus("no_credentials"),
						PublicModelID:   mapping.PublicID,
						UpstreamModelID: mapping.UpstreamID,
						Endpoint:        ep,
					})
				}
				continue
			}
			for _, cred := range mc.conn.Credentials {
				if cred.IsAvailable(nowMs) {
					continue
				}
				key := mc.conn.ID + "::" + cred.ID
				if seen[key] {
					continue
				}
				seen[key] = true
				status := cred.Status
				if !cred.Enabled {
					status = store.StatusDisabled
				}
				diag.Unavailable = append(diag.Unavailable, UnavailableCredential{
					ConnectionID:    mc.conn.ID,
					ConnectionName:  mc.conn.Name,
					Protocol:        mc.conn.Protocol,
					CredentialID:    cred.ID,
					CredentialLabel: cred.Label,
					Status:          status,
					Enabled:         cred.Enabled,
					CooldownUntil:   cred.CooldownUntil,
					LastError:       cred.LastError,
					LastErrorStatus: cred.LastErrorStatus,
					PublicModelID:   mapping.PublicID,
					UpstreamModelID: mapping.UpstreamID,
					Endpoint:        ep,
				})
			}
		}
	}
	return diag
}
