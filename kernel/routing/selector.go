package routing

import (
	"sort"
	"strings"
	"sync"

	"github.com/meimingqi222/polywire/kernel/store"
)

type AffinityInput struct {
	SessionID  string
	FallbackID string
	TurnKey    string
	UserID     string
	Scope      string
}

type SelectionPlan struct {
	Targets       []RouteTarget
	CacheKey      string
	SessionKey    string
	BoundAuthKey  string
	BoundHit      bool
	AffinityOn    bool
	AffinityMode  string
	SessionTtlMs  int64
	FallbackKey   string
	FallbackSessK string
}

type laneCandidate struct {
	key     string
	connID  string
	credID  string
	rep     RouteTarget
	targets []RouteTarget
	ord     int
}

var rrState = struct {
	sync.Mutex
	cursors map[string]int
}{cursors: make(map[string]int)}

func ResetSelectionStateForTest() {
	rrState.Lock()
	rrState.cursors = make(map[string]int)
	rrState.Unlock()
}

func laneKeyOf(t RouteTarget) string { return LaneAuthKey(t.ConnectionID, t.CredentialID) }

func sameLaneTier(a, b RouteTarget) bool {
	return a.IsWildcard == b.IsWildcard &&
		a.GroupOrder == b.GroupOrder &&
		a.ConnectionPriority == b.ConnectionPriority &&
		a.CredentialPriority == b.CredentialPriority &&
		a.IsTranslated == b.IsTranslated &&
		a.TranslationOrder == b.TranslationOrder
}

func normalizeWeight(v int) int {
	if v <= 0 {
		return 1
	}
	return v
}

func weightedPickIndex(weights []int, cursorKey string) int {
	total := 0
	for _, w := range weights {
		total += normalizeWeight(w)
	}
	if total <= 0 {
		return 0
	}
	rrState.Lock()
	cursor := rrState.cursors[cursorKey] % total
	rrState.cursors[cursorKey] = (cursor + 1) % total
	rrState.Unlock()
	remaining := cursor
	for i, w := range weights {
		w = normalizeWeight(w)
		if remaining < w {
			return i
		}
		remaining -= w
	}
	return len(weights) - 1
}

func windowApplies(w store.QuotaWindow, model string) bool {
	if w.Scope == nil || len(w.Scope.Models) == 0 {
		return true
	}
	model = strings.ToLower(model)
	for _, m := range w.Scope.Models {
		m = strings.ToLower(strings.TrimSpace(m))
		if m == "" {
			continue
		}
		if m == model || strings.Contains(model, m) || strings.Contains(m, model) {
			return true
		}
	}
	return false
}

func windowUsedFraction(w store.QuotaWindow) (float64, bool) {
	if w.Unlimited {
		return 0, true
	}
	if w.Unit == "percent" {
		if w.Used != nil {
			used := *w.Used
			if used > 1 {
				used /= 100
			}
			if used < 0 {
				used = 0
			}
			if used > 1 {
				used = 1
			}
			return used, true
		}
		if w.Remaining != nil {
			remaining := *w.Remaining
			if remaining > 1 {
				remaining /= 100
			}
			if remaining < 0 {
				remaining = 0
			}
			if remaining > 1 {
				remaining = 1
			}
			return 1 - remaining, true
		}
		return 0, false
	}
	if w.Total != nil && *w.Total > 0 {
		if w.Remaining != nil {
			used := (*w.Total - *w.Remaining) / *w.Total
			if used < 0 {
				used = 0
			}
			if used > 1 {
				used = 1
			}
			return used, true
		}
		if w.Used != nil {
			used := *w.Used / *w.Total
			if used < 0 {
				used = 0
			}
			if used > 1 {
				used = 1
			}
			return used, true
		}
	}
	if w.Remaining != nil {
		if *w.Remaining > 0 {
			return 0, true
		}
		return 1, true
	}
	return 0, false
}

type quotaRow struct {
	lane  *laneCandidate
	used  float64
	known bool
	reset int64
}

func quotaEvidence(cred store.ApiCredential, model string) quotaRow {
	row := quotaRow{}
	snap := cred.Quota
	if snap == nil {
		return row
	}
	if snap.Unlimited || (snap.Allowance != nil && snap.Allowance.State == "unlimited") {
		return quotaRow{known: true}
	}
	if snap.Allowance != nil && snap.Allowance.State == "not-included" {
		return quotaRow{used: 1, known: true}
	}
	bestUsed := -1.0
	var windows []store.QuotaWindow
	if snap.Allowance != nil {
		windows = snap.Allowance.Windows
	}
	for _, w := range windows {
		if w.Aside || !windowApplies(w, model) {
			continue
		}
		used, ok := windowUsedFraction(w)
		if !ok {
			continue
		}
		if used > bestUsed {
			bestUsed = used
		}
		if w.ResetsAtMs != nil && *w.ResetsAtMs > 0 && (row.reset == 0 || *w.ResetsAtMs < row.reset) {
			row.reset = *w.ResetsAtMs
		}
	}
	if bestUsed >= 0 {
		row.used = bestUsed
		row.known = true
	}
	return row
}

func quotaRows(lanes []*laneCandidate, creds map[string]store.ApiCredential) []quotaRow {
	rows := make([]quotaRow, 0, len(lanes))
	for _, lane := range lanes {
		cred, ok := creds[lane.key]
		row := quotaRow{lane: lane}
		if ok {
			row = quotaEvidence(cred, lane.rep.UpstreamModelID)
			row.lane = lane
		}
		rows = append(rows, row)
	}
	return rows
}

func quotaSpent(row quotaRow, cfg Settings) bool {
	return row.known && row.used >= cfg.QuotaSpentShare
}

func orderLanesByQuota(lanes []*laneCandidate, creds map[string]store.ApiCredential, cfg Settings, leastUsed bool) []*laneCandidate {
	if len(lanes) < 2 {
		return lanes
	}
	rows := quotaRows(lanes, creds)
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if leastUsed {
			if a.known != b.known {
				return a.known
			}
			return a.known && b.known && a.used < b.used
		}
		bandOf := func(row quotaRow) int {
			if !row.known || row.used < cfg.QuotaLowShare {
				return 0
			}
			if row.used >= cfg.QuotaSpentShare {
				return 2
			}
			return 1
		}
		ba, bb := bandOf(a), bandOf(b)
		if ba != bb {
			return ba < bb
		}
		if ba == 0 {
			if a.known != b.known {
				return a.known
			}
			if a.reset != b.reset {
				if a.reset == 0 {
					return false
				}
				if b.reset == 0 {
					return true
				}
				return a.reset < b.reset
			}
			return false
		}
		return a.used < b.used
	})
	out := make([]*laneCandidate, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.lane)
	}
	return out
}

func pickWeightedLane(lanes []*laneCandidate, scope, user string) *laneCandidate {
	if len(lanes) == 1 {
		return lanes[0]
	}
	type connGroup struct {
		connID string
		weight int
		lanes  []*laneCandidate
	}
	groups := make([]*connGroup, 0)
	byConn := make(map[string]*connGroup)
	for _, lane := range lanes {
		g := byConn[lane.connID]
		if g == nil {
			g = &connGroup{connID: lane.connID, weight: normalizeWeight(lane.rep.ConnectionWeight)}
			byConn[lane.connID] = g
			groups = append(groups, g)
		}
		g.lanes = append(g.lanes, lane)
	}
	connWeights := make([]int, len(groups))
	for i, g := range groups {
		connWeights[i] = g.weight
	}
	g := groups[weightedPickIndex(connWeights, "conn|"+user+"|"+scope)]
	if len(g.lanes) == 1 {
		return g.lanes[0]
	}
	minCredPriority := g.lanes[0].rep.CredentialPriority
	credPool := make([]*laneCandidate, 0, len(g.lanes))
	for _, lane := range g.lanes {
		if lane.rep.CredentialPriority < minCredPriority {
			minCredPriority = lane.rep.CredentialPriority
		}
	}
	for _, lane := range g.lanes {
		if lane.rep.CredentialPriority == minCredPriority {
			credPool = append(credPool, lane)
		}
	}
	if len(credPool) == 1 {
		return credPool[0]
	}
	credWeights := make([]int, len(credPool))
	for i, lane := range credPool {
		credWeights[i] = normalizeWeight(lane.rep.CredentialWeight)
	}
	return credPool[weightedPickIndex(credWeights, "cred|"+user+"|"+g.connID)]
}

func metadataString(conn store.ProviderConnection, key string) string {
	if conn.Metadata == nil {
		return ""
	}
	if v, ok := conn.Metadata[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// ApplyConnectionOverrides mirrors copilot-api's metadata overrides: when every
// connection in the selected priority tier that declares an override agrees,
// that override wins; mixed declarations fall back to the global setting.
func ApplyConnectionOverrides(cfg Settings, targets []RouteTarget, conns []store.ProviderConnection) Settings {
	if len(targets) == 0 || len(conns) == 0 {
		return cfg
	}
	byID := make(map[string]store.ProviderConnection, len(conns))
	for _, conn := range conns {
		byID[conn.ID] = conn
	}
	first := targets[0]
	connSeen := make(map[string]bool)
	strategySet := make(map[string]bool)
	affinitySet := make(map[string]bool)
	for _, target := range targets {
		if !sameLaneTier(first, target) || connSeen[target.ConnectionID] {
			continue
		}
		connSeen[target.ConnectionID] = true
		conn, ok := byID[target.ConnectionID]
		if !ok {
			continue
		}
		if v := metadataString(conn, "routingStrategy"); validStrategyValue(v) {
			strategySet[v] = true
		}
		if v := metadataString(conn, "affinity"); validAffinityValue(v) {
			affinitySet[v] = true
		}
	}
	if len(strategySet) == 1 {
		for v := range strategySet {
			cfg.Strategy = v
		}
	}
	if len(affinitySet) == 1 {
		for v := range affinitySet {
			cfg.Affinity = v
			cfg.SessionAffinity = v != AffinityOff
		}
	}
	return NormalizeSettings(cfg)
}

func validStrategyValue(v string) bool {
	switch v {
	case StrategyQuota, StrategyRoundRobin, StrategyFillFirst, StrategyLeastUsed:
		return true
	default:
		return false
	}
}

func validAffinityValue(v string) bool {
	switch v {
	case AffinitySession, AffinityTurn, AffinityAuto, AffinityOff:
		return true
	default:
		return false
	}
}

// PrepareTargets applies session affinity first, then the configured same-priority
// strategy, and returns targets reordered for dispatch while preserving failover order.
func PrepareTargets(targets []RouteTarget, creds map[string]store.ApiCredential, cfg Settings, affinity *AffinityStore, in AffinityInput) SelectionPlan {
	cfg = NormalizeSettings(cfg)
	plan := SelectionPlan{
		Targets:      append([]RouteTarget(nil), targets...),
		AffinityMode: cfg.Affinity,
		SessionTtlMs: cfg.SessionAffinityTtlMs,
	}
	if len(targets) == 0 {
		return plan
	}
	if in.Scope == "" {
		in.Scope = targets[0].PublicModelID
	}
	if in.SessionID != "" {
		plan.CacheKey = SessionCacheKey(in.SessionID, in.Scope, "any", in.UserID)
		plan.SessionKey = SessionAffinityKey(in.SessionID, in.UserID)
	}
	if in.FallbackID != "" && in.FallbackID != in.SessionID {
		plan.FallbackKey = SessionCacheKey(in.FallbackID, in.Scope, "any", in.UserID)
		plan.FallbackSessK = SessionAffinityKey(in.FallbackID, in.UserID)
	}
	plan.AffinityOn = cfg.SessionAffinity && cfg.Affinity != AffinityOff && in.SessionID != "" && affinity != nil
	exactContinuation := IsResponseContinuationSession(in.SessionID)

	lanes := make([]*laneCandidate, 0)
	byLane := make(map[string]*laneCandidate)
	for i, target := range targets {
		key := laneKeyOf(target)
		lane := byLane[key]
		if lane == nil {
			lane = &laneCandidate{key: key, connID: target.ConnectionID, credID: target.CredentialID, rep: target, ord: i}
			byLane[key] = lane
			lanes = append(lanes, lane)
		}
		lane.targets = append(lane.targets, target)
	}
	if len(lanes) == 0 {
		return plan
	}
	first := lanes[0].rep
	eligible := make([]*laneCandidate, 0, len(lanes))
	for _, lane := range lanes {
		if sameLaneTier(first, lane.rep) {
			eligible = append(eligible, lane)
		}
	}
	if len(eligible) == 0 {
		eligible = []*laneCandidate{lanes[0]}
	}

	var hit *AffinityEntry
	if plan.AffinityOn || exactContinuation {
		lookupMode := cfg.Affinity
		if exactContinuation {
			// An exact Responses continuation is a correctness binding, not a
			// cache-locality preference: it remains active even when optional
			// session affinity is off, and it is not released by auto/turn evidence.
			lookupMode = AffinitySession
		}
		hit = affinity.Get(plan.CacheKey, in.TurnKey, lookupMode, cfg.SessionAffinityTtlMs, true)
		if hit == nil && plan.FallbackKey != "" {
			if fb := affinity.Get(plan.FallbackKey, in.TurnKey, lookupMode, cfg.SessionAffinityTtlMs, true); fb != nil {
				hit = fb
			}
		}
		if hit == nil {
			if broad := affinity.GetBySession(plan.SessionKey, in.TurnKey, lookupMode); broad != nil {
				hit = broad
			}
		}
	}

	chosen := eligible[0]
	if hit != nil {
		if lane := byLane[hit.AuthKey]; lane != nil {
			eligibleHit := false
			for _, cand := range eligible {
				if cand == lane {
					eligibleHit = true
					break
				}
			}
			if eligibleHit {
				row := quotaEvidence(creds[lane.key], lane.rep.UpstreamModelID)
				if !quotaSpent(row, cfg) {
					chosen = lane
					plan.BoundHit = true
					plan.BoundAuthKey = hit.AuthKey
				}
			}
		}
	}

	orderedEligible := append([]*laneCandidate(nil), eligible...)
	if !plan.BoundHit {
		switch cfg.Strategy {
		case StrategyRoundRobin:
			chosen = pickWeightedLane(eligible, in.Scope, in.UserID)
		case StrategyQuota, StrategyLeastUsed:
			orderedEligible = orderLanesByQuota(eligible, creds, cfg, cfg.Strategy == StrategyLeastUsed)
			chosen = orderedEligible[0]
		case StrategyFillFirst:
			chosen = eligible[0]
		}
	}

	orderedKeys := make(map[string]bool)
	orderedLanes := make([]*laneCandidate, 0, len(lanes))
	push := func(lane *laneCandidate) {
		if lane == nil || orderedKeys[lane.key] {
			return
		}
		orderedKeys[lane.key] = true
		orderedLanes = append(orderedLanes, lane)
	}
	push(chosen)
	if cfg.Strategy == StrategyQuota || cfg.Strategy == StrategyLeastUsed {
		for _, lane := range orderedEligible {
			push(lane)
		}
	}
	for _, lane := range eligible {
		push(lane)
	}
	for _, lane := range lanes {
		push(lane)
	}

	// Reorder only the first same-tier target of each lane. Keeping every
	// fallback endpoint/model in its original ranked position prevents one
	// credential's degraded target from overtaking another credential's
	// preferred native target during failover.
	eligibleLanes := make(map[*laneCandidate]bool, len(eligible))
	for _, lane := range eligible {
		eligibleLanes[lane] = true
	}
	out := make([]RouteTarget, 0, len(targets))
	for _, lane := range orderedLanes {
		if eligibleLanes[lane] && len(lane.targets) > 0 {
			out = append(out, lane.targets[0])
		}
	}
	for i, target := range targets {
		lane := byLane[laneKeyOf(target)]
		if lane != nil && lane.ord == i && eligibleLanes[lane] {
			continue
		}
		out = append(out, target)
	}
	plan.Targets = out
	return plan
}
