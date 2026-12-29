package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/meimingqi222/polywire/kernel/pluginbus"
	"github.com/meimingqi222/polywire/kernel/store"
)

const defaultRefreshLeadTime = 5 * time.Minute

type inflightRefresh struct {
	done chan struct{}
	cred store.ApiCredential
	err  error
}

// Refresher coalesces concurrent OAuth/token refreshes per (connectionID, credentialID)
// and applies the returned AuthPatch atomically onto ConnectionStore without clobbering
// concurrent updates to models, quotas, or sibling credentials.
type Refresher struct {
	store    *store.ConnectionStore
	leadTime time.Duration
	nowFn    func() time.Time

	mu       sync.Mutex
	inflight map[string]*inflightRefresh
}

func NewRefresher(s *store.ConnectionStore) *Refresher {
	return &Refresher{
		store:    s,
		leadTime: defaultRefreshLeadTime,
		nowFn:    time.Now,
		inflight: make(map[string]*inflightRefresh),
	}
}

// NeedsRefresh inspects standard expiration keys in cred.Context (expiresAtMs / expiresAt / expires_at).
func (r *Refresher) NeedsRefresh(cred store.ApiCredential) bool {
	if cred.Value == "" {
		return true
	}
	expMs, ok := extractExpiresAtMs(cred.Context)
	if !ok || expMs <= 0 {
		return false
	}
	return r.nowFn().UnixMilli()+r.leadTime.Milliseconds() >= expMs
}

// EnsureFresh refreshes cred if force is true or its token is near expiry.
// Concurrent requests for the same (conn.ID, cred.ID) coalesce into a single RefreshAuth call.
func (r *Refresher) EnsureFresh(
	ctx context.Context,
	conn store.ProviderConnection,
	cred store.ApiCredential,
	plugin pluginbus.ProviderPlugin,
	force bool,
) (store.ApiCredential, error) {
	if plugin == nil || plugin.Auth() == nil {
		return cred, nil
	}
	if !force && !r.NeedsRefresh(cred) {
		return cred, nil
	}

	key := conn.ID + "::" + cred.ID
	r.mu.Lock()
	if call, exists := r.inflight[key]; exists {
		r.mu.Unlock()
		select {
		case <-call.done:
			return call.cred, call.err
		case <-ctx.Done():
			return cred, ctx.Err()
		}
	}
	call := &inflightRefresh{done: make(chan struct{})}
	r.inflight[key] = call
	r.mu.Unlock()

	// Execute singleflight refresh using latest snapshot from store so we don't refresh stale state.
	updated, err := r.executeRefresh(ctx, conn, cred, plugin.Auth())
	call.cred = updated
	call.err = err

	r.mu.Lock()
	delete(r.inflight, key)
	close(call.done)
	r.mu.Unlock()

	return updated, err
}

func (r *Refresher) executeRefresh(
	ctx context.Context,
	conn store.ProviderConnection,
	cred store.ApiCredential,
	authCap pluginbus.AuthCapability,
) (store.ApiCredential, error) {
	// Re-read latest credential from store in case another caller just finished refreshing.
	if latestConn, ok := r.store.Get(conn.ID); ok {
		conn = *latestConn
		for _, c := range latestConn.Credentials {
			if c.ID == cred.ID {
				cred = c
				break
			}
		}
	}

	patch, err := authCap.RefreshAuth(ctx, conn, cred)
	if err != nil {
		return cred, fmt.Errorf("refresh auth (%s/%s): %w", conn.ID, cred.ID, err)
	}
	if patch == nil {
		return cred, nil
	}

	updated, ok := r.store.ApplyAuthPatch(conn.ID, cred.ID, patch)
	if !ok {
		return cred, nil
	}
	// Best-effort atomic persistence so refreshed tokens survive restarts.
	_ = r.store.Save()
	return *updated, nil
}

func extractExpiresAtMs(ctxMap map[string]any) (int64, bool) {
	if len(ctxMap) == 0 {
		return 0, false
	}
	for _, key := range []string{"expiresAtMs", "expiresAt", "expires_at", "tokenExpiresAt", "copilotTokenExpiresAt"} {
		raw, ok := ctxMap[key]
		if !ok || raw == nil {
			continue
		}
		if v, ok := toInt64(raw); ok && v > 0 {
			// Normalize Unix seconds (< 1e12) to milliseconds
			if v < 1_000_000_000_000 {
				v *= 1000
			}
			return v, true
		}
	}
	return 0, false
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case string:
		i, err := strconv.ParseInt(n, 10, 64)
		return i, err == nil
	default:
		return 0, false
	}
}
