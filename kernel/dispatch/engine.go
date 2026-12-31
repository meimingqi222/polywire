package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/meimingqi222/polywire/kernel/auth"
	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/resilience"
	"github.com/meimingqi222/polywire/kernel/routing"
	"github.com/meimingqi222/polywire/kernel/store"
	"github.com/meimingqi222/polywire/proto/dialect"
	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/pipeline"
	"github.com/meimingqi222/polywire/proto/pipeline/replay"
	"github.com/meimingqi222/polywire/proto/wire"
	"github.com/meimingqi222/polywire/proto/wire/responses"
	"github.com/meimingqi222/polywire/proto/wire/sse"
)

const (
	defaultCooldown5xxMs = 30_000
	defaultCooldown429Ms = 60_000
)

var streamBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 16*1024)
		return &buf
	},
}

// DispatchMetric captures per-request observability metrics emitted to observers (SQLite WAL, SSE logs).
type DispatchMetric struct {
	TimestampMs      int64             `json:"timestampMs"`
	UserID           string            `json:"userId,omitempty"`
	Model            string            `json:"model"`
	UpstreamModel    string            `json:"upstreamModel"`
	SourceEndpoint   string            `json:"sourceEndpoint"`
	TargetEndpoint   string            `json:"targetEndpoint"`
	ConnectionID     string            `json:"connectionId"`
	ConnectionName   string            `json:"connectionName"`
	Protocol         string            `json:"protocol"`
	PluginID         string            `json:"pluginId,omitempty"`
	CredentialID     string            `json:"credentialId"`
	Stream           bool              `json:"stream"`
	Translated       bool              `json:"translated"`
	StatusCode       int               `json:"statusCode"`
	ErrorMessage     string            `json:"errorMessage,omitempty"`
	InputTokens      int               `json:"inputTokens"`
	OutputTokens     int               `json:"outputTokens"`
	CacheReadTokens  int               `json:"cacheReadTokens"`
	CacheWriteTokens int               `json:"cacheWriteTokens"`
	DurationMs       int64             `json:"durationMs"`
	TTFTMs           int64             `json:"ttftMs,omitempty"`
	FirstTokenMs     int64             `json:"firstTokenMs,omitempty"`
	TranslationMs    int64             `json:"translationMs,omitempty"`
	RequestBody      string            `json:"requestBody,omitempty"`
	ResponseBody     string            `json:"responseBody,omitempty"`
	RequestHeaders   map[string]string `json:"requestHeaders,omitempty"`
	ResponseHeaders  map[string]string `json:"responseHeaders,omitempty"`
	BodiesTruncated  bool              `json:"bodiesTruncated,omitempty"`
}

// Engine is the core Fast/Slow Path request dispatcher with layered routing,
// bounded concurrency queue, coalesced OAuth refresh, and failover.
type Engine struct {
	Store           *store.ConnectionStore
	Bus             *pluginbus.Registry
	Translator      *pipeline.Translator
	Queue           *resilience.ConcurrencyQueue
	Refresher       *auth.Refresher
	RoutingGroups   *store.RoutingGroupStore
	RoutingSettings *routing.SettingsStore
	Affinity        *routing.AffinityStore
	OnComplete      func(DispatchMetric)
}

func NewEngine(s *store.ConnectionStore, bus *pluginbus.Registry, tr *pipeline.Translator) *Engine {
	if tr == nil {
		tr = pipeline.NewDefaultTranslator(nil, nil)
	}
	return &Engine{
		Store:           s,
		Bus:             bus,
		Translator:      tr,
		Queue:           resilience.NewConcurrencyQueue(resilience.QueueConfig{}),
		Refresher:       auth.NewRefresher(s),
		RoutingSettings: routing.NewSettingsStore(""),
		Affinity:        routing.NewAffinityStore(),
	}
}

// Request represents one normalized incoming gateway inference request.
type Request struct {
	SourceEndpoint   string // "chat" | "messages" | "responses" | "gemini"
	Model            string
	Stream           bool
	RawBody          []byte
	ForwardedHeaders http.Header
	UserID           string
	SocketHistory    *replay.StatelessTranscript // Private to this connection, including store:false.
	CaptureLevel     string                      // "none" | "metadata" | "headers" | "full"
	MaxBodyBytes     int
	observeFrame     func(wire.SSEFrame)
}

// Observe final Responses events before exposing them to the caller. Both
// paths already have parsed frames here, including frames emitted at EOF.
func (r *Request) writeFrame(w io.Writer, frame wire.SSEFrame) error {
	if r.observeFrame != nil {
		r.observeFrame(frame)
	}
	return sse.FormatFrame(w, frame)
}

// Result holds the completed upstream or translated response.
// Callers of streaming results should defer res.Close() so the concurrency slot and upstream body
// are always released even if StreamWrite is never called or panics.
type Result struct {
	Target      routing.RouteTarget
	StatusCode  int
	ContentType string
	Headers     http.Header
	Stream      bool
	Body        []byte
	StreamWrite func(w io.Writer, flusher http.Flusher) error

	closeOnce sync.Once
	closeFn   func()
}

// Close idempotently releases any held concurrency slot and closes any unread upstream stream body.
func (r *Result) Close() {
	if r == nil {
		return
	}
	r.closeOnce.Do(func() {
		if r.closeFn != nil {
			r.closeFn()
		}
	})
}

func credLaneKey(connID, credID string) string {
	return connID + "::" + credID
}

// Dispatch selects ranked RouteTargets and executes either the zero-overhead Fast Path
// (same wire) or Slow Path (polywire/proto cross-wire translation) with bounded concurrency,
// coalesced OAuth token refresh, and automatic failover.
func (e *Engine) Dispatch(ctx context.Context, req *Request) (*Result, error) {
	startedAt := time.Now()
	conns := e.Store.List()
	nowMs := startedAt.UnixMilli()

	// Expand virtual routing group alias if matched (e.g. "smart" -> ["claude-sonnet-4-6", "gpt-5.4"]).
	var targets []routing.RouteTarget
	var matchedGroup store.RoutingGroup
	groupMatched := false
	if e.RoutingGroups != nil {
		if g, expanded, ok := e.RoutingGroups.ResolveAliasGroup(req.Model); ok && len(expanded) > 0 {
			matchedGroup = g
			groupMatched = true
			type targetDedupKey struct {
				connID, credID, upstreamModel, endpoint string
			}
			seenTarget := make(map[targetDedupKey]struct{})
			for candidateIdx, candidateModel := range expanded {
				for _, t := range routing.BuildAndRankTargets(conns, e.Bus, candidateModel, req.SourceEndpoint, nowMs) {
					t.GroupOrder = candidateIdx
					dk := targetDedupKey{t.ConnectionID, t.CredentialID, t.UpstreamModelID, t.Endpoint}
					if _, dup := seenTarget[dk]; dup {
						continue
					}
					seenTarget[dk] = struct{}{}
					targets = append(targets, t)
				}
			}
		}
	}
	if len(targets) == 0 {
		targets = routing.BuildAndRankTargets(conns, e.Bus, req.Model, req.SourceEndpoint, nowMs)
	}
	if len(targets) == 0 {
		nr := e.buildNoRouteError(req, conns, nowMs)
		e.emitMetric(startedAt, req, noRouteMetricTarget(req, nr), nr.httpStatus(), nr.Error(), nil, nil, false, 0, 0, 0)
		return nil, nr
	}

	cfg := routing.ApplyConnectionOverrides(e.RoutingSettings.Config(), targets, conns)
	if groupMatched {
		switch strings.ToLower(strings.TrimSpace(matchedGroup.Affinity)) {
		case routing.AffinitySession, routing.AffinityTurn, routing.AffinityAuto, routing.AffinityOff:
			cfg.Affinity = strings.ToLower(strings.TrimSpace(matchedGroup.Affinity))
			cfg.SessionAffinity = cfg.Affinity != routing.AffinityOff
		}
	}
	sessIDs := routing.ExtractSessionIDs(req.ForwardedHeaders, req.RawBody)
	credLookup := make(map[string]store.ApiCredential)
	for _, c := range conns {
		for _, cred := range c.Credentials {
			credLookup[routing.LaneAuthKey(c.ID, cred.ID)] = cred
		}
	}
	scope := req.Model
	if groupMatched {
		scope = "group/" + matchedGroup.ID
	}
	plan := routing.PrepareTargets(targets, credLookup, cfg, e.Affinity, routing.AffinityInput{
		SessionID:  sessIDs.PrimaryID,
		FallbackID: sessIDs.FallbackID,
		TurnKey:    sessIDs.TurnKey,
		UserID:     req.UserID,
		Scope:      scope,
	})
	targets = plan.Targets
	affinityRebindNeeded := false
	commitAffinity := func(target routing.RouteTarget) {
		if !plan.AffinityOn || e.Affinity == nil {
			return
		}
		authKey := routing.LaneAuthKey(target.ConnectionID, target.CredentialID)
		if plan.BoundAuthKey == "" || !plan.BoundHit || plan.BoundAuthKey == authKey || affinityRebindNeeded {
			e.Affinity.Set(plan.CacheKey, plan.SessionKey, authKey, scope, sessIDs.TurnKey, plan.SessionTtlMs)
		}
	}

	triedTargets := make([]bool, len(targets))
	var lastErr error
	var lastTarget routing.RouteTarget
	var lastTranslationMs int64

	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		// Collect ranked unique credential lane keys among untried targets.
		var candidateKeys []string
		seenKey := make(map[string]bool)
		for i, t := range targets {
			if triedTargets[i] {
				continue
			}
			k := credLaneKey(t.ConnectionID, t.CredentialID)
			if !seenKey[k] {
				seenKey[k] = true
				candidateKeys = append(candidateKeys, k)
			}
		}
		if len(candidateKeys) == 0 {
			break
		}

		// Acquire a concurrency slot on the first unsaturated lane (saturated lane skip + bounded FIFO wait).
		chosenKey := candidateKeys[0]
		releaseSlot := func() {}
		if e.Queue != nil {
			var qerr error
			chosenKey, releaseSlot, qerr = e.Queue.AcquireAny(ctx, candidateKeys)
			if qerr != nil {
				return nil, qerr
			}
		}

		// Find the highest-ranked untried target belonging to chosenKey.
		targetIdx := -1
		for i, t := range targets {
			if !triedTargets[i] && credLaneKey(t.ConnectionID, t.CredentialID) == chosenKey {
				targetIdx = i
				break
			}
		}
		if targetIdx < 0 {
			releaseSlot()
			break
		}
		triedTargets[targetIdx] = true
		target := targets[targetIdx]

		conn, ok := e.Store.Get(target.ConnectionID)
		if !ok {
			releaseSlot()
			continue
		}
		cred, ok := findCredential(*conn, target.CredentialID)
		if !ok {
			releaseSlot()
			continue
		}
		plugin, ok := e.Bus.ByProtocol(target.Protocol)
		if !ok || plugin.Transport() == nil {
			releaseSlot()
			continue
		}

		// Optional provider admission gate (e.g. per-account pacing)
		if hooks := plugin.Hooks(); hooks != nil {
			if err := hooks.Admit(ctx, *conn); err != nil {
				releaseSlot()
				lastErr = err
				lastTarget = target
				lastTranslationMs = 0
				continue
			}
		}

		// Proactive OAuth/token refresh before upstream invoke (force refresh when probing
		// an auth_error credential after its backoff cooldown expires).
		if e.Refresher != nil && plugin.Auth() != nil {
			forceRefresh := cred.Status == store.StatusAuthError
			if refreshed, rerr := e.Refresher.EnsureFresh(ctx, *conn, cred, plugin, forceRefresh); rerr == nil {
				cred = refreshed
			}
		}

		res, translationMs, err := e.invokeTarget(ctx, req, target, *conn, cred, plugin.Transport())

		// Reactive single retry on 401/403 when plugin supports Auth refresh
		if err != nil && e.Refresher != nil && plugin.Auth() != nil {
			var upErr *pluginbus.UpstreamError
			if errors.As(err, &upErr) && (upErr.StatusCode == http.StatusUnauthorized || upErr.StatusCode == http.StatusForbidden) {
				if refreshed, rerr := e.Refresher.EnsureFresh(ctx, *conn, cred, plugin, true); rerr == nil && refreshed.Value != "" {
					cred = refreshed
					res, translationMs, err = e.invokeTarget(ctx, req, target, *conn, cred, plugin.Transport())
				}
			}
		}

		if err == nil {
			e.Store.MarkCredentialReady(conn.ID, cred.ID)
			commitAffinity(target)
			if !res.Stream {
				releaseSlot()
				if req.SourceEndpoint == "responses" && res.StatusCode >= 200 && res.StatusCode < 300 {
					e.bindResponseContinuation(req.UserID, responseIDFromBody(res.Body), target)
				}
				e.emitMetric(startedAt, req, target, res.StatusCode, "", res.Body, res.Headers, false, 0, 0, translationMs, plan.CacheKey)
				return res, nil
			}
			// Streaming: bind releaseSlot + stream body cleanup to res.Close() (idempotent via sync.Once)
			// so resources are released both when StreamWrite finishes and if a caller aborts early.
			prevClose := res.closeFn
			res.closeFn = func() {
				if prevClose != nil {
					prevClose()
				}
				releaseSlot()
			}
			origWrite := res.StreamWrite
			res.StreamWrite = func(w io.Writer, flusher http.Flusher) error {
				defer res.Close()
				var ttftMs int64
				mw := &firstWriteObserver{w: w, start: startedAt, ttftMs: &ttftMs}
				capWriter := &captureWriter{w: mw, max: captureLimit(req)}
				watchAutoUsage := plan.AffinityOn && plan.AffinityMode == routing.AffinityAuto && plan.CacheKey != ""
				watchResponseID := req.SourceEndpoint == "responses" && res.StatusCode >= 200 && res.StatusCode < 300
				upstreamWriter := io.Writer(capWriter)
				var scanWriter *sseScanWriter
				streamResponseID := ""
				var firstTokenMs int64
				lane := routing.LaneAuthKey(target.ConnectionID, target.CredentialID)
				scanWriter = &sseScanWriter{
					w:      capWriter,
					parser: sse.NewParser(),
					onFrame: func(frame wire.SSEFrame) {
						if firstTokenMs == 0 && frameHasContentToken(frame.Data, req.SourceEndpoint) {
							firstTokenMs = time.Since(startedAt).Milliseconds()
						}
						if watchResponseID && streamResponseID == "" {
							if id := responseIDFromBody(frame.Data); id != "" {
								streamResponseID = id
								e.bindResponseContinuation(req.UserID, id, target)
							}
						}
						if watchAutoUsage {
							var usage DispatchMetric
							applyUsageFromJSON(frame.Data, &usage)
							if usage.CacheReadTokens > 0 {
								e.Affinity.NoteCacheRead(plan.CacheKey, lane, int64(usage.CacheReadTokens))
							}
						}
					},
				}
				upstreamWriter = scanWriter
				werr := origWrite(upstreamWriter, flusher)
				if scanWriter != nil {
					scanWriter.Flush()
					if watchResponseID && streamResponseID != "" {
						e.bindResponseContinuation(req.UserID, streamResponseID, target)
					}
				}
				errMsg := ""
				if werr != nil {
					if errors.Is(werr, context.Canceled) && res.StatusCode >= 200 && res.StatusCode < 300 {
						// Client closed the stream after receiving a 2xx response; don't report as an upstream error.
						errMsg = ""
					} else {
						errMsg = werr.Error()
					}
				}
				e.emitMetric(startedAt, req, target, res.StatusCode, errMsg, capWriter.buf.Bytes(), res.Headers, capWriter.truncated, ttftMs, firstTokenMs, translationMs, plan.CacheKey)
				return werr
			}
			return res, nil
		}

		releaseSlot()
		lastErr = err
		lastTarget = target
		lastTranslationMs = translationMs

		if errors.Is(err, replay.ErrPreviousResponseNotFound) {
			e.emitMetric(startedAt, req, target, http.StatusBadRequest, err.Error(), nil, nil, false, 0, 0, translationMs)
			return nil, err
		}
		// Semantic incompatibility MUST NOT cool down a healthy upstream credential.
		// It may still rebind this conversation: otherwise a cache-affined but
		// incapable lane would reject the same payload shape on every turn.
		if wire.IsPayloadUnsupported(err) {
			lane := routing.LaneAuthKey(conn.ID, cred.ID)
			if plan.BoundAuthKey == lane {
				affinityRebindNeeded = true
			}
			continue
		}
		var upErr *pluginbus.UpstreamError
		if errors.As(err, &upErr) {
			detail := SummarizeUpstreamErrorBody(upErr.Body)
			if detail == "" {
				detail = fmt.Sprintf("upstream returned HTTP %d", upErr.StatusCode)
			}
			if upErr.StatusCode == http.StatusTooManyRequests {
				lane := routing.LaneAuthKey(conn.ID, cred.ID)
				e.Affinity.InvalidateAuth(lane)
				if plan.BoundAuthKey == lane {
					affinityRebindNeeded = true
				}
				cooldownMs := int64(defaultCooldown429Ms)
				if upErr.RetryAfterMs > 0 {
					cooldownMs = upErr.RetryAfterMs
				}
				e.Store.MarkCredentialCooldown(conn.ID, cred.ID, time.Now().UnixMilli()+cooldownMs, upErr.StatusCode, detail)
				continue
			}
			if upErr.StatusCode >= 500 {
				lane := routing.LaneAuthKey(conn.ID, cred.ID)
				e.Affinity.InvalidateAuth(lane)
				if plan.BoundAuthKey == lane {
					affinityRebindNeeded = true
				}
				e.Store.MarkCredentialCooldown(conn.ID, cred.ID, time.Now().UnixMilli()+defaultCooldown5xxMs, upErr.StatusCode, detail)
				continue
			}
			if upErr.StatusCode == http.StatusUnauthorized || upErr.StatusCode == http.StatusForbidden {
				lane := routing.LaneAuthKey(conn.ID, cred.ID)
				e.Affinity.InvalidateAuth(lane)
				if plan.BoundAuthKey == lane {
					affinityRebindNeeded = true
				}
				e.Store.MarkCredentialAuthError(conn.ID, cred.ID, upErr.StatusCode, detail)
				continue
			}
			// Other 4xx client errors do not retry across accounts
			if upErr.StatusCode >= 400 && upErr.StatusCode < 500 {
				e.emitMetric(startedAt, req, target, upErr.StatusCode, upErr.Error(), nil, nil, false, 0, 0, translationMs)
				return nil, upErr
			}
		}
	}
	if lastErr != nil {
		if lastTarget.UpstreamModelID == "" {
			lastTarget = routing.RouteTarget{UpstreamModelID: req.Model, Endpoint: req.SourceEndpoint}
		}
		e.emitMetric(startedAt, req, lastTarget, errorHTTPStatus(lastErr), lastErr.Error(), nil, nil, false, 0, 0, lastTranslationMs)
		return nil, lastErr
	}
	nr := &NoRouteError{Model: req.Model, Endpoint: req.SourceEndpoint}
	e.emitMetric(startedAt, req, noRouteMetricTarget(req, nr), nr.httpStatus(), nr.Error(), nil, nil, false, 0, 0, 0)
	return nil, nr
}

func (e *Engine) invokeTarget(
	ctx context.Context,
	req *Request,
	target routing.RouteTarget,
	conn store.ProviderConnection,
	cred store.ApiCredential,
	transport pluginbus.TransportCapability,
) (*Result, int64, error) {
	// Keep the original delta intact for retries and routes with different capabilities.
	history := req.SocketHistory
	var turn replay.StoredTranscript
	if req.SourceEndpoint == "responses" && history == nil {
		d := transport.Dialect()
		if target.IsTranslated || conn.StripPreviousResponseID || (d != nil && d.Traits().StripPreviousResponseID) {
			history = e.Translator.HTTPTranscript(req.UserID)
		}
	}
	if history != nil {
		raw, expanded, storeAllowed, err := history.ExpandRequest(ctx, req.RawBody)
		if err != nil {
			return nil, 0, err
		}
		attempt := *req
		attempt.RawBody = raw
		req = &attempt
		turn = expanded
		if storeAllowed || req.SocketHistory != nil {
			prevObserve := req.observeFrame
			req.observeFrame = func(frame wire.SSEFrame) {
				if prevObserve != nil {
					prevObserve(frame)
				}
				history.SnoopFrame(ctx, frame, turn)
			}
		} else {
			history = nil
		}
	}
	var res *Result
	var ms int64
	var err error
	if target.IsTranslated {
		res, ms, err = e.executeSlowPath(ctx, req, target, conn, cred, transport)
	} else {
		res, err = e.executeFastPath(ctx, req, target, conn, cred, transport)
	}
	if err == nil && history != nil && !res.Stream && res.StatusCode >= 200 && res.StatusCode < 300 {
		history.RecordResult(ctx, res.Body, turn)
	}
	return res, ms, err
}

func (e *Engine) emitMetric(
	startedAt time.Time,
	req *Request,
	target routing.RouteTarget,
	status int,
	errMsg string,
	respBody []byte,
	respHeaders http.Header,
	respTruncated bool,
	ttftMs int64,
	firstTokenMs int64,
	translationMs int64,
	affinityCacheKeys ...string,
) {
	m := DispatchMetric{
		TimestampMs:    time.Now().UnixMilli(),
		UserID:         req.UserID,
		Model:          req.Model,
		UpstreamModel:  target.UpstreamModelID,
		SourceEndpoint: req.SourceEndpoint,
		TargetEndpoint: target.Endpoint,
		ConnectionID:   target.ConnectionID,
		ConnectionName: target.ConnectionName,
		Protocol:       target.Protocol,
		PluginID:       pluginIDForProtocol(e.Bus, target.Protocol),
		CredentialID:   target.CredentialID,
		Stream:         req.Stream,
		Translated:     target.IsTranslated,
		StatusCode:     status,
		ErrorMessage:   errMsg,
		DurationMs:     time.Since(startedAt).Milliseconds(),
		TTFTMs:         ttftMs,
		FirstTokenMs:   firstTokenMs,
		TranslationMs:  translationMs,
	}
	level := strings.ToLower(strings.TrimSpace(req.CaptureLevel))
	if level == "" {
		level = "metadata"
	}
	if len(respBody) > 0 {
		extractUsageIntoMetric(respBody, &m)
	}
	if e.Affinity != nil && m.CacheReadTokens > 0 && len(affinityCacheKeys) > 0 {
		e.Affinity.NoteCacheRead(affinityCacheKeys[0], routing.LaneAuthKey(target.ConnectionID, target.CredentialID), int64(m.CacheReadTokens))
	}
	if level == "none" || e.OnComplete == nil {
		return
	}
	if level == "headers" || level == "full" {
		m.RequestHeaders = captureHeaderMap(req.ForwardedHeaders)
		m.ResponseHeaders = captureHeaderMap(respHeaders)
		if len(m.ResponseHeaders) == 0 {
			m.ResponseHeaders = map[string]string{}
		}
		if resType := responseContentType(respBody); resType != "" {
			if _, ok := m.ResponseHeaders["Content-Type"]; !ok {
				m.ResponseHeaders["Content-Type"] = resType
			}
		}
	}
	if level == "full" {
		limit := req.MaxBodyBytes
		if limit <= 0 {
			limit = 65536
		}
		m.BodiesTruncated = respTruncated
		if len(req.RawBody) > 0 {
			if len(req.RawBody) > limit {
				m.RequestBody = string(req.RawBody[:limit])
				m.BodiesTruncated = true
			} else {
				m.RequestBody = string(req.RawBody)
			}
		}
		if len(respBody) > 0 {
			if len(respBody) > limit {
				m.ResponseBody = string(respBody[:limit])
				m.BodiesTruncated = true
			} else {
				m.ResponseBody = string(respBody)
			}
		}
	}
	e.OnComplete(m)
}

func responseIDFromBody(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var envelope struct {
		ID       string `json:"id"`
		Object   string `json:"object"`
		Status   string `json:"status"`
		Type     string `json:"type"`
		Output   any    `json:"output"`
		Response struct {
			ID string `json:"id"`
		} `json:"response"`
	}
	if json.Unmarshal(trimmed, &envelope) != nil {
		return ""
	}
	if envelope.Response.ID != "" {
		return envelope.Response.ID
	}
	if envelope.ID != "" && (envelope.Object == "response" || envelope.Status != "" || envelope.Output != nil) {
		return envelope.ID
	}
	return ""
}

func (e *Engine) bindResponseContinuation(userID, responseID string, target routing.RouteTarget) {
	if e.Affinity == nil || responseID == "" {
		return
	}
	cfg := routing.DefaultSettings()
	if e.RoutingSettings != nil {
		cfg = e.RoutingSettings.Config()
	}
	sessionID := routing.ResponseContinuationSessionID(responseID)
	cacheKey := routing.SessionCacheKey(sessionID, "responses", "any", userID)
	sessionKey := routing.SessionAffinityKey(sessionID, userID)
	e.Affinity.Set(cacheKey, sessionKey, routing.LaneAuthKey(target.ConnectionID, target.CredentialID), "responses", "", cfg.SessionAffinityTtlMs)
}

func responseContentType(respBody []byte) string {
	trimmed := bytes.TrimSpace(respBody)
	if len(trimmed) == 0 {
		return ""
	}
	if bytes.HasPrefix(trimmed, []byte("data:")) || bytes.Contains(trimmed, []byte("\ndata:")) {
		return "text/event-stream"
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		return "application/json"
	}
	return "text/plain"
}

func captureLimit(req *Request) int {
	if strings.EqualFold(strings.TrimSpace(req.CaptureLevel), "none") {
		return 0
	}
	if req.MaxBodyBytes > 0 {
		return req.MaxBodyBytes
	}
	return 65536
}

type sseScanWriter struct {
	w       io.Writer
	parser  *sse.Parser
	onFrame func(wire.SSEFrame)
}

func (s *sseScanWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		for _, frame := range s.parser.Feed(p) {
			s.onFrame(frame)
		}
	}
	return s.w.Write(p)
}

func (s *sseScanWriter) Flush() {
	for _, frame := range s.parser.Flush() {
		s.onFrame(frame)
	}
}

type captureWriter struct {
	w         io.Writer
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (c *captureWriter) Write(p []byte) (int, error) {
	if c.max > 0 && c.buf.Len() < c.max {
		remain := c.max - c.buf.Len()
		if len(p) <= remain {
			c.buf.Write(p)
		} else {
			c.buf.Write(p[:remain])
			c.truncated = true
		}
	} else if c.max > 0 && len(p) > 0 {
		c.truncated = true
	}
	return c.w.Write(p)
}

func captureHeaderMap(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, vals := range h {
		low := strings.ToLower(k)
		switch low {
		case "authorization", "x-api-key", "api-key", "x-goog-api-key", "proxy-authorization", "cookie", "set-cookie":
			if len(vals) > 0 {
				out[k] = "***"
			}
			continue
		}
		if len(vals) > 0 {
			v := strings.Join(vals, ", ")
			if len(v) > 512 {
				v = v[:512] + "…"
			}
			out[k] = v
		}
	}
	return out
}

func extractUsageIntoMetric(body []byte, m *DispatchMetric) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return
	}
	if trimmed[0] == '{' {
		applyUsageFromJSON(trimmed, m)
		return
	}
	// SSE stream: scan data: lines for usage payloads.
	for _, rawLine := range bytes.Split(body, []byte("\n")) {
		line := bytes.TrimSpace(rawLine)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) || payload[0] != '{' {
			continue
		}
		applyUsageFromJSON(payload, m)
	}
}

func applyUsageFromJSON(data []byte, m *DispatchMetric) {
	var root map[string]any
	if json.Unmarshal(data, &root) != nil {
		return
	}
	var walk func(node any, depth int)
	walk = func(node any, depth int) {
		if depth > 5 {
			return
		}
		obj, ok := node.(map[string]any)
		if !ok {
			return
		}
		for _, key := range []string{"usage", "usageMetadata", "usage_metadata"} {
			if u, ok := obj[key].(map[string]any); ok {
				applyUsageMap(u, m)
			}
		}
		for _, v := range obj {
			switch child := v.(type) {
			case map[string]any:
				walk(child, depth+1)
			case []any:
				for _, item := range child {
					if _, ok := item.(map[string]any); ok {
						walk(item, depth+1)
					}
				}
			}
		}
	}
	walk(root, 0)
}

func usageNum(m map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch n := v.(type) {
			case float64:
				return int(n), true
			case int:
				return n, true
			case json.Number:
				if i, err := n.Int64(); err == nil {
					return int(i), true
				}
			}
		}
	}
	return 0, false
}

func applyUsageMap(u map[string]any, m *DispatchMetric) {
	prompt, hasPrompt := usageNum(u, "prompt_tokens", "promptTokens")
	completion, hasCompletion := usageNum(u, "completion_tokens", "completionTokens")
	input, hasInput := usageNum(u, "input_tokens", "inputTokens")
	output, hasOutput := usageNum(u, "output_tokens", "outputTokens")
	cacheRead, hasCacheRead := usageNum(u, "cache_read_input_tokens", "cacheReadInputTokens")
	cacheCreate, hasCacheCreate := usageNum(u, "cache_creation_input_tokens", "cacheCreationInputTokens")
	gemPrompt, hasGemPrompt := usageNum(u, "promptTokenCount")
	gemOut, hasGemOut := usageNum(u, "candidatesTokenCount")
	gemCache, hasGemCache := usageNum(u, "cachedContentTokenCount")
	_, hasOpenAIInputDetails := u["input_tokens_details"].(map[string]any)
	if details, ok := u["prompt_tokens_details"].(map[string]any); ok {
		if v, ok := usageNum(details, "cached_tokens"); ok && v > 0 {
			cacheRead, hasCacheRead = v, true
		}
	}
	if details, ok := u["input_tokens_details"].(map[string]any); ok {
		if v, ok := usageNum(details, "cached_tokens"); ok && v > 0 {
			cacheRead, hasCacheRead = v, true
		}
	}
	switch {
	case hasPrompt || hasCompletion:
		if hasPrompt {
			m.InputTokens = prompt
		}
		if hasCompletion {
			m.OutputTokens = completion
		}
		if hasCacheRead && cacheRead > 0 {
			m.CacheReadTokens = cacheRead
		}
		if hasCacheCreate && cacheCreate > 0 {
			m.CacheWriteTokens = cacheCreate
		}
	case hasGemPrompt || hasGemOut:
		if hasGemPrompt {
			m.InputTokens = gemPrompt
		}
		if hasGemOut {
			m.OutputTokens = gemOut
		}
		if hasGemCache && gemCache > 0 {
			m.CacheReadTokens = gemCache
		}
	case hasInput || hasOutput:
		// OpenAI Responses input_tokens already includes input_tokens_details.cached_tokens;
		// Anthropic Messages input_tokens is net (excludes cache_read/cache_creation).
		totalIn := input
		if !hasOpenAIInputDetails {
			totalIn = input + cacheRead + cacheCreate
		}
		if hasInput {
			m.InputTokens = totalIn
		}
		if hasOutput {
			m.OutputTokens = output
		}
		if hasCacheRead && cacheRead > 0 {
			m.CacheReadTokens = cacheRead
		}
		if hasCacheCreate && cacheCreate > 0 {
			m.CacheWriteTokens = cacheCreate
		}
	}
}

func pluginIDForProtocol(bus *pluginbus.Registry, protocol string) string {
	if bus == nil {
		return ""
	}
	if p, ok := bus.ByProtocol(protocol); ok && p != nil {
		return p.Manifest().ID
	}
	return ""
}

func frameHasContentToken(data []byte, endpoint string) bool {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) || trimmed[0] != '{' {
		return false
	}
	var root map[string]any
	if json.Unmarshal(trimmed, &root) != nil {
		return false
	}
	switch endpoint {
	case "chat":
		return chatFrameHasContent(root)
	case "messages":
		return messagesFrameHasContent(root)
	case "responses":
		return responsesFrameHasContent(root)
	case "gemini":
		return geminiFrameHasContent(root)
	default:
		return chatFrameHasContent(root) || messagesFrameHasContent(root) || responsesFrameHasContent(root) || geminiFrameHasContent(root)
	}
}

func tokenTextValue(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) != ""
	case []any:
		for _, item := range x {
			if tokenTextValue(item) {
				return true
			}
		}
	case map[string]any:
		for _, key := range []string{"text", "content", "thinking"} {
			if tokenTextValue(x[key]) {
				return true
			}
		}
	}
	return false
}

func chatFrameHasContent(root map[string]any) bool {
	choices, _ := root["choices"].([]any)
	for _, raw := range choices {
		choice, _ := raw.(map[string]any)
		for _, key := range []string{"delta", "message"} {
			msg, _ := choice[key].(map[string]any)
			for _, field := range []string{"content", "reasoning_content", "refusal"} {
				if tokenTextValue(msg[field]) {
					return true
				}
			}
		}
	}
	return false
}

func messagesFrameHasContent(root map[string]any) bool {
	typ, _ := root["type"].(string)
	if typ != "content_block_delta" {
		return false
	}
	delta, _ := root["delta"].(map[string]any)
	return tokenTextValue(delta["text"]) || tokenTextValue(delta["thinking"])
}

func responsesFrameHasContent(root map[string]any) bool {
	typ, _ := root["type"].(string)
	if strings.HasSuffix(typ, ".delta") && (strings.Contains(typ, "output_text") || strings.Contains(typ, "reasoning")) {
		if tokenTextValue(root["delta"]) {
			return true
		}
	}
	if typ == "response.completed" || typ == "response.output_item.done" {
		return tokenTextValue(root["response"]) || tokenTextValue(root["item"])
	}
	return false
}

func geminiFrameHasContent(root map[string]any) bool {
	candidates, _ := root["candidates"].([]any)
	for _, raw := range candidates {
		candidate, _ := raw.(map[string]any)
		content, _ := candidate["content"].(map[string]any)
		if tokenTextValue(content["parts"]) {
			return true
		}
	}
	return false
}

type firstWriteObserver struct {
	w      io.Writer
	start  time.Time
	ttftMs *int64
	seen   bool
}

func (f *firstWriteObserver) Write(p []byte) (int, error) {
	if !f.seen && len(p) > 0 {
		f.seen = true
		*f.ttftMs = time.Since(f.start).Milliseconds()
	}
	return f.w.Write(p)
}

func findCredential(conn store.ProviderConnection, credID string) (store.ApiCredential, bool) {
	for _, c := range conn.Credentials {
		if c.ID == credID {
			return c, true
		}
	}
	return store.ApiCredential{}, false
}

// executeFastPath rewrites only the top-level "model" key (avoiding full AST decoding of
// multi-megabyte messages/input arrays) and streams upstream bytes directly to the caller.
func (e *Engine) executeFastPath(
	ctx context.Context,
	req *Request,
	target routing.RouteTarget,
	conn store.ProviderConnection,
	cred store.ApiCredential,
	transport pluginbus.TransportCapability,
) (*Result, error) {
	outboundBody, err := rewriteTopLevelModel(req.RawBody, target.UpstreamModelID)
	if err != nil {
		return nil, err
	}
	var dState dialect.State
	if d := transport.Dialect(); d != nil {
		outboundBody, dState, err = d.TransformRequest(dialect.Context{
			Model:  target.UpstreamModelID,
			Issuer: conn.ID,
		}, ir.Wire(target.Endpoint), outboundBody)
		if err != nil {
			return nil, err
		}
	}

	invResp, err := transport.Invoke(ctx, &pluginbus.InvokeRequest{
		Endpoint:         target.Endpoint,
		UpstreamModelID:  target.UpstreamModelID,
		Stream:           req.Stream,
		Body:             outboundBody,
		ForwardedHeaders: req.ForwardedHeaders,
		Connection:       conn,
		Credential:       cred,
	})
	if err != nil {
		return nil, err
	}
	if upErr := upstreamErrorFromResponse(target, invResp); upErr != nil {
		return nil, upErr
	}
	statusCode := invResp.StatusCode
	if statusCode == 0 {
		statusCode = http.StatusOK
	}

	if !invResp.Stream {
		body := invResp.Body
		if d := transport.Dialect(); d != nil {
			body, err = d.TransformResult(dState, ir.Wire(target.Endpoint), body)
			if err != nil {
				return nil, err
			}
		}
		ct := invResp.ContentType
		if ct == "" {
			ct = "application/json"
		}
		return &Result{
			Target:      target,
			StatusCode:  statusCode,
			ContentType: ct,
			Headers:     invResp.Headers,
			Stream:      false,
			Body:        body,
		}, nil
	}

	// Streaming Fast Path: zero-copy buffered pass-through (or synchronous dialect frame transform)
	var dialectTx wire.StreamFrameTransformer
	if d := transport.Dialect(); d != nil {
		tx := d.WrapStream(dState, ir.Wire(target.Endpoint))
		if _, isPass := tx.(dialect.PassThroughStreamTransformer); !isPass {
			dialectTx = tx
		}
	}

	if req.observeFrame != nil && dialectTx == nil {
		dialectTx = dialect.PassThroughStreamTransformer{}
	}
	return &Result{
		Target:      target,
		StatusCode:  statusCode,
		ContentType: "text/event-stream",
		Headers:     invResp.Headers,
		Stream:      true,
		closeFn:     func() { _ = invResp.StreamBody.Close() },
		StreamWrite: func(w io.Writer, flusher http.Flusher) error {
			defer invResp.StreamBody.Close()
			bufPtr := streamBufPool.Get().(*[]byte)
			defer streamBufPool.Put(bufPtr)
			buf := *bufPtr

			if dialectTx == nil {
				for {
					n, rerr := invResp.StreamBody.Read(buf)
					if n > 0 {
						if _, werr := w.Write(buf[:n]); werr != nil {
							return werr
						}
						if flusher != nil {
							flusher.Flush()
						}
					}
					if rerr != nil {
						if errors.Is(rerr, io.EOF) {
							return nil
						}
						return rerr
					}
				}
			}

			parser := sse.NewParser()
			for {
				n, rerr := invResp.StreamBody.Read(buf)
				if n > 0 {
					for _, frame := range parser.Feed(buf[:n]) {
						outFrames, terr := dialectTx.Transform(frame)
						if terr != nil {
							return terr
						}
						for _, of := range outFrames {
							if werr := req.writeFrame(w, of); werr != nil {
								return werr
							}
						}
						if flusher != nil {
							flusher.Flush()
						}
					}
				}
				if rerr != nil {
					if errors.Is(rerr, io.EOF) {
						for _, frame := range parser.Flush() {
							outFrames, err := dialectTx.Transform(frame)
							if err != nil {
								return err
							}
							for _, of := range outFrames {
								if err := req.writeFrame(w, of); err != nil {
									return err
								}
							}
						}
						tail, err := dialectTx.Flush()
						if err != nil {
							return err
						}
						for _, of := range tail {
							if err := req.writeFrame(w, of); err != nil {
								return err
							}
						}
						if flusher != nil {
							flusher.Flush()
						}
						return nil
					}
					return rerr
				}
			}
		},
	}, nil
}

// executeSlowPath performs full IR cross-wire translation via polywire/proto.
func (e *Engine) executeSlowPath(
	ctx context.Context,
	req *Request,
	target routing.RouteTarget,
	conn store.ProviderConnection,
	cred store.ApiCredential,
	transport pluginbus.TransportCapability,
) (*Result, int64, error) {
	t0 := time.Now()
	sourceWire := ir.Wire(req.SourceEndpoint)
	targetWire := ir.Wire(target.Endpoint)
	streamFlag := req.Stream

	rewrittenReq, err := rewriteTopLevelModel(req.RawBody, target.UpstreamModelID)
	if err != nil {
		return nil, 0, err
	}

	tr, err := e.Translator.TranslateRequest(pipeline.TranslateRequestParams{
		Source:      sourceWire,
		Target:      targetWire,
		RawPayload:  rewrittenReq,
		Stream:      &streamFlag,
		ReplayScope: conn.ID + ":" + req.UserID,
		TargetProfile: ir.TargetProfile{
			Wire:             targetWire,
			ProviderID:       target.Protocol,
			Model:            target.UpstreamModelID,
			Issuer:           conn.ID,
			SupportedEfforts: target.SupportedEfforts,
		},
		Dialect: transport.Dialect(),
		DialectContext: dialect.Context{
			Model:  target.UpstreamModelID,
			Issuer: conn.ID,
		},
	})
	reqTransMs := time.Since(t0).Milliseconds()
	if err != nil {
		return nil, reqTransMs, err
	}

	if sourceWire == ir.WireResponses {
		tr.ResponseID = responses.NewResponseID()
	}
	invResp, err := transport.Invoke(ctx, &pluginbus.InvokeRequest{
		Endpoint:         target.Endpoint,
		UpstreamModelID:  target.UpstreamModelID,
		Stream:           req.Stream,
		Body:             tr.EncodedPayload,
		ForwardedHeaders: req.ForwardedHeaders,
		Connection:       conn,
		Credential:       cred,
	})
	if err != nil {
		return nil, reqTransMs, err
	}
	if upErr := upstreamErrorFromResponse(target, invResp); upErr != nil {
		return nil, reqTransMs, upErr
	}
	statusCode := invResp.StatusCode
	if statusCode == 0 {
		statusCode = http.StatusOK
	}

	if !invResp.Stream {
		t1 := time.Now()
		translated, _, err := e.Translator.TranslateResult(sourceWire, targetWire, invResp.Body, tr, transport.Dialect(), conn.ID)
		totalTransMs := reqTransMs + time.Since(t1).Milliseconds()
		if err != nil {
			return nil, totalTransMs, err
		}
		return &Result{
			Target:      target,
			StatusCode:  statusCode,
			ContentType: "application/json",
			Headers:     invResp.Headers,
			Stream:      false,
			Body:        translated,
		}, totalTransMs, nil
	}

	st, err := e.Translator.NewStreamTranslator(sourceWire, targetWire, tr, transport.Dialect(), conn.ID)
	if err != nil {
		invResp.StreamBody.Close()
		return nil, reqTransMs, err
	}

	return &Result{
		Target:      target,
		StatusCode:  statusCode,
		ContentType: "text/event-stream",
		Headers:     invResp.Headers,
		Stream:      true,
		closeFn:     func() { _ = invResp.StreamBody.Close() },
		StreamWrite: func(w io.Writer, flusher http.Flusher) error {
			defer invResp.StreamBody.Close()
			bufPtr := streamBufPool.Get().(*[]byte)
			defer streamBufPool.Put(bufPtr)
			buf := *bufPtr

			parser := sse.NewParser()
			for {
				n, rerr := invResp.StreamBody.Read(buf)
				if n > 0 {
					for _, inFrame := range parser.Feed(buf[:n]) {
						outFrames, ferr := st.Feed(inFrame)
						if ferr != nil {
							return ferr
						}
						for _, of := range outFrames {
							if werr := req.writeFrame(w, of); werr != nil {
								return werr
							}
						}
						if len(outFrames) > 0 && flusher != nil {
							flusher.Flush()
						}
					}
				}
				if rerr != nil {
					if errors.Is(rerr, io.EOF) {
						for _, inFrame := range parser.Flush() {
							outFrames, ferr := st.Feed(inFrame)
							if ferr != nil {
								return ferr
							}
							for _, of := range outFrames {
								if werr := req.writeFrame(w, of); werr != nil {
									return werr
								}
							}
						}
						tail, ferr := st.Flush()
						if ferr != nil {
							return ferr
						}
						for _, of := range tail {
							if werr := req.writeFrame(w, of); werr != nil {
								return werr
							}
						}
						if flusher != nil {
							flusher.Flush()
						}
						return nil
					}
					return rerr
				}
			}
		},
	}, reqTransMs, nil
}

// rewriteTopLevelModel mutates only the top-level "model" key without unmarshaling nested arrays.
func rewriteTopLevelModel(raw []byte, upstreamModel string) ([]byte, error) {
	if upstreamModel == "" {
		return raw, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return raw, nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return nil, err
	}
	modelBytes, err := json.Marshal(upstreamModel)
	if err != nil {
		return nil, err
	}
	top["model"] = modelBytes
	return json.Marshal(top)
}

// upstreamErrorFromResponse converts a non-2xx InvokeResponse (e.g. from custom or UDS transports
// that return status codes in-band instead of an *UpstreamError) into *pluginbus.UpstreamError.
func upstreamErrorFromResponse(target routing.RouteTarget, invResp *pluginbus.InvokeResponse) *pluginbus.UpstreamError {
	if invResp == nil {
		return &pluginbus.UpstreamError{
			StatusCode: http.StatusBadGateway,
			Body:       "empty upstream response",
			Provider:   target.Protocol,
		}
	}
	if invResp.StatusCode == 0 || (invResp.StatusCode >= 200 && invResp.StatusCode < 300) {
		return nil
	}
	body := invResp.Body
	if invResp.Stream && invResp.StreamBody != nil {
		b, _ := io.ReadAll(io.LimitReader(invResp.StreamBody, 64*1024))
		_ = invResp.StreamBody.Close()
		body = b
	}
	var retryMs int64
	if invResp.Headers != nil {
		if raw := strings.TrimSpace(invResp.Headers.Get("Retry-After")); raw != "" {
			if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
				retryMs = int64(secs) * 1000
			} else if t, err := http.ParseTime(raw); err == nil {
				if d := time.Until(t); d > 0 {
					retryMs = d.Milliseconds()
				}
			}
		}
	}
	return &pluginbus.UpstreamError{
		StatusCode:   invResp.StatusCode,
		Body:         string(body),
		Provider:     target.Protocol,
		RetryAfterMs: retryMs,
	}
}

// NoRouteError is returned when no healthy candidate can serve (Model, Endpoint).
// StatusCode is zero for a genuine 404 (the model/endpoint is not configured). When
// matching routes exist but every credential is temporarily unavailable (rate-limit
// cooldown, quota exhaustion, auth backoff, or disabled), StatusCode carries the
// appropriate non-404 status and Reason explains the upstream failure.
type NoRouteError struct {
	Model    string
	Endpoint string

	StatusCode   int
	ErrorKind    string
	Reason       string
	RetryAfterMs int64

	// Diagnostic fields used for metrics/logs when a matching route was unavailable.
	ConnectionID    string
	ConnectionName  string
	Protocol        string
	CredentialID    string
	UpstreamModelID string
	TargetEndpoint  string
}

func (e *NoRouteError) httpStatus() int {
	if e.StatusCode != 0 {
		return e.StatusCode
	}
	return http.StatusNotFound
}

func (e *NoRouteError) Error() string {
	if e.StatusCode != 0 && e.Reason != "" {
		return fmt.Sprintf("model %q is temporarily unavailable: %s", e.Model, e.Reason)
	}
	return fmt.Sprintf("no available upstream target for model %q on endpoint %q", e.Model, e.Endpoint)
}

func noRouteMetricTarget(req *Request, nr *NoRouteError) routing.RouteTarget {
	t := routing.RouteTarget{
		ConnectionID:    nr.ConnectionID,
		ConnectionName:  nr.ConnectionName,
		Protocol:        nr.Protocol,
		CredentialID:    nr.CredentialID,
		PublicModelID:   req.Model,
		UpstreamModelID: nr.UpstreamModelID,
		Endpoint:        nr.TargetEndpoint,
	}
	if t.UpstreamModelID == "" {
		t.UpstreamModelID = req.Model
	}
	if t.Endpoint == "" {
		t.Endpoint = req.SourceEndpoint
	}
	t.IsTranslated = t.Endpoint != req.SourceEndpoint
	return t
}

func errorHTTPStatus(err error) int {
	var upErr *pluginbus.UpstreamError
	if errors.As(err, &upErr) {
		return upErr.StatusCode
	}
	var noRoute *NoRouteError
	if errors.As(err, &noRoute) {
		return noRoute.httpStatus()
	}
	if errors.Is(err, replay.ErrPreviousResponseNotFound) || wire.IsPayloadUnsupported(err) {
		return http.StatusBadRequest
	}
	if errors.Is(err, resilience.ErrQueueFull) || errors.Is(err, resilience.ErrQueueTimeout) {
		return http.StatusTooManyRequests
	}
	return http.StatusBadGateway
}

// buildNoRouteError explains why BuildAndRankTargets produced no usable targets. If the
// model/endpoint matched at least one enabled connection, it converts the most relevant
// credential failure into a 429/502/503 NoRouteError instead of a misleading 404.
func (e *Engine) buildNoRouteError(req *Request, conns []store.ProviderConnection, nowMs int64) *NoRouteError {
	nr := &NoRouteError{Model: req.Model, Endpoint: req.SourceEndpoint}
	diag := routing.DiagnoseUnavailable(conns, e.Bus, req.Model, req.SourceEndpoint, nowMs)
	if !diag.ModelMatched || len(diag.Unavailable) == 0 {
		return nr
	}
	best := selectUnavailable(diag.Unavailable)
	status, kind, reason, retryAfterMs := describeUnavailable(best, nowMs)
	nr.StatusCode = status
	nr.ErrorKind = kind
	nr.Reason = reason
	nr.RetryAfterMs = retryAfterMs
	nr.ConnectionID = best.ConnectionID
	nr.ConnectionName = best.ConnectionName
	nr.Protocol = best.Protocol
	nr.CredentialID = best.CredentialID
	nr.UpstreamModelID = best.UpstreamModelID
	nr.TargetEndpoint = best.Endpoint
	return nr
}

func unavailablePriority(c routing.UnavailableCredential) int {
	statusCode := unavailableErrorStatus(c)
	switch c.Status {
	case store.StatusQuotaExhausted:
		return 0
	case store.StatusCooldown:
		if statusCode == http.StatusTooManyRequests {
			return 1
		}
		if statusCode >= 500 {
			return 2
		}
		return 3
	case store.StatusAuthError:
		return 4
	case store.StatusDisabled:
		return 5
	default:
		return 6
	}
}

func unavailableErrorStatus(c routing.UnavailableCredential) int {
	if c.LastErrorStatus != 0 {
		return c.LastErrorStatus
	}
	// Backward compatibility for credentials persisted before LastErrorStatus existed:
	// older versions stored reasons like "http_429" in LastError.
	if strings.HasPrefix(c.LastError, "http_") {
		if code, err := strconv.Atoi(strings.TrimPrefix(c.LastError, "http_")); err == nil {
			return code
		}
	}
	return 0
}

func selectUnavailable(cands []routing.UnavailableCredential) routing.UnavailableCredential {
	best := cands[0]
	bestPriority := unavailablePriority(best)
	for _, c := range cands[1:] {
		p := unavailablePriority(c)
		if p < bestPriority {
			best, bestPriority = c, p
			continue
		}
		if p != bestPriority {
			continue
		}
		// Prefer the credential with a concrete upstream reason; then the one that
		// recovers soonest so Retry-After is as small as possible.
		if best.LastError == "" && c.LastError != "" {
			best = c
			continue
		}
		if best.CooldownUntil > 0 && c.CooldownUntil > 0 && c.CooldownUntil < best.CooldownUntil {
			best = c
		}
	}
	return best
}

func describeUnavailable(c routing.UnavailableCredential, nowMs int64) (status int, kind, reason string, retryAfterMs int64) {
	statusCode := unavailableErrorStatus(c)
	switch c.Status {
	case store.StatusQuotaExhausted:
		status, kind, reason = http.StatusTooManyRequests, "rate_limit_error", "上游额度已耗尽"
	case store.StatusCooldown:
		switch {
		case statusCode == http.StatusTooManyRequests:
			status, kind, reason = http.StatusTooManyRequests, "rate_limit_error", "上游速率限制或额度不足"
		case statusCode >= 500:
			status, kind, reason = http.StatusServiceUnavailable, "upstream_unavailable", "上游服务暂时不可用"
		default:
			status, kind, reason = http.StatusServiceUnavailable, "upstream_unavailable", "凭证处于冷却中"
		}
		if c.CooldownUntil > nowMs {
			retryAfterMs = c.CooldownUntil - nowMs
		}
	case store.StatusAuthError:
		status, kind, reason = http.StatusBadGateway, "upstream_auth_error", "上游凭证鉴权失败"
		if c.CooldownUntil > nowMs {
			retryAfterMs = c.CooldownUntil - nowMs
		}
	case store.StatusDisabled:
		status, kind, reason = http.StatusServiceUnavailable, "no_available_credential", "凭证已禁用"
	default:
		status, kind, reason = http.StatusServiceUnavailable, "no_available_credential", "没有可用凭证"
	}
	if detail := strings.TrimSpace(c.LastError); detail != "" && unavailableErrorStatus(c) == 0 {
		reason += "：" + detail
	} else if detail := strings.TrimSpace(c.LastError); detail != "" && !strings.HasPrefix(detail, "http_") {
		reason += "：" + detail
	}
	var who []string
	if c.ConnectionName != "" {
		who = append(who, c.ConnectionName)
	}
	if c.CredentialLabel != "" {
		who = append(who, c.CredentialLabel)
	} else if c.CredentialID != "" {
		who = append(who, c.CredentialID)
	}
	if len(who) > 0 {
		reason = strings.Join(who, " / ") + "：" + reason
	}
	return status, kind, reason, retryAfterMs
}
