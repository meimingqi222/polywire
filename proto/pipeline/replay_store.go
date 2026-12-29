package pipeline

import "github.com/meimingqi222/polywire/proto/pipeline/replay"

// ReplayStore is aliased to replay.Store so callers can import either pipeline or pipeline/replay.
type ReplayStore = replay.Store

// MemoryReplayStore is aliased to replay.MemoryStore.
type MemoryReplayStore = replay.MemoryStore

// NewMemoryReplayStore creates a bounded in-memory ReplayStore.
func NewMemoryReplayStore(maxEntries, maxBytes int) *MemoryReplayStore {
	return replay.NewMemoryStore(maxEntries, maxBytes)
}

// HTTPTranscript scopes the configured shared replay store to a gateway principal.
func (t *Translator) HTTPTranscript(userID string) *replay.StatelessTranscript {
	return replay.NewStatelessTranscript(t.replay, "http:"+userID)
}
