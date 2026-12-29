package replay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/proto/wire"
)

const (
	transcriptNamespace = "responses-stateless-transcript-v1"
	transcriptTTL       = 2 * time.Hour
)

// ErrPreviousResponseNotFound indicates a Responses continuation could not be resolved
// locally; callers should surface HTTP 400 with code "previous_response_not_found" so
// Codex/Responses clients retry with the full transcript.
var ErrPreviousResponseNotFound = errors.New("previous_response_not_found: full input replay required")

// StoredTranscript holds the accumulated self-contained input + instructions for a response_id.
type StoredTranscript struct {
	Input        []any  `json:"input"`
	Instructions string `json:"instructions,omitempty"`
}

// StatelessTranscript maintains caller/socket-scoped history for Responses clients
// targeting stateless upstreams (Chat/Messages/Gemini or stripPreviousResponseId endpoints).
type StatelessTranscript struct {
	store Store
	scope string
}

func NewStatelessTranscript(store Store, scope string) *StatelessTranscript {
	return &StatelessTranscript{store: store, scope: scope}
}

func (t *StatelessTranscript) key(responseID string) string {
	return hashKey(t.scope, responseID)
}

func normalizeInputToItems(input any) []any {
	if input == nil {
		return []any{}
	}
	if s, ok := input.(string); ok {
		return []any{map[string]any{
			"role":    "user",
			"content": []any{map[string]any{"type": "input_text", "text": s}},
		}}
	}
	if arr, ok := input.([]any); ok {
		out := make([]any, len(arr))
		copy(out, arr)
		return out
	}
	return []any{}
}

// ExpandRequest expands `previous_response_id` into a full self-contained `input` array
// and returns the rewritten payload plus the accumulated history needed for recording the turn.
// Returns ErrPreviousResponseNotFound when `previous_response_id` is set but absent from Store.
func (t *StatelessTranscript) ExpandRequest(ctx context.Context, raw []byte) ([]byte, StoredTranscript, bool, error) {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return raw, StoredTranscript{}, false, err
	}
	delta := normalizeInputToItems(payload["input"])
	instructions := strVal(payload["instructions"])
	storeAllowed := true
	if b, ok := payload["store"].(bool); ok {
		storeAllowed = b
	}

	prevID := strings.TrimSpace(strVal(payload["previous_response_id"]))
	if prevID == "" {
		return raw, StoredTranscript{Input: delta, Instructions: instructions}, storeAllowed, nil
	}
	if t.store == nil {
		return nil, StoredTranscript{}, storeAllowed, ErrPreviousResponseNotFound
	}
	cachedRaw, hit := t.store.Get(ctx, transcriptNamespace, t.key(prevID))
	if !hit {
		return nil, StoredTranscript{}, storeAllowed, ErrPreviousResponseNotFound
	}
	var cached StoredTranscript
	if err := json.Unmarshal(cachedRaw, &cached); err != nil || cached.Input == nil {
		return nil, StoredTranscript{}, storeAllowed, ErrPreviousResponseNotFound
	}

	combined := make([]any, 0, len(cached.Input)+len(delta))
	combined = append(combined, cached.Input...)
	combined = append(combined, delta...)
	if instructions == "" {
		instructions = cached.Instructions
	}

	payload["input"] = combined
	if instructions != "" {
		payload["instructions"] = instructions
	}
	delete(payload, "previous_response_id")

	rewritten, err := json.Marshal(payload)
	if err != nil {
		return nil, StoredTranscript{}, storeAllowed, err
	}
	return rewritten, StoredTranscript{Input: combined, Instructions: instructions}, storeAllowed, nil
}

// RecordTurn persists (input + output) under responseID for subsequent continuations.
// Over HTTP, callers must skip recording when store==false; over WebSocket, sockets keep
// their own turns regardless of store (matching Codex CLI behavior).
func (t *StatelessTranscript) RecordTurn(ctx context.Context, responseID string, turn StoredTranscript, output []any) {
	if t.store == nil || responseID == "" || responseID == "resp_unknown" {
		return
	}
	next := make([]any, 0, len(turn.Input)+len(output))
	next = append(next, turn.Input...)
	next = append(next, output...)
	rec := StoredTranscript{
		Input:        next,
		Instructions: turn.Instructions,
	}
	if b, err := json.Marshal(rec); err == nil {
		t.store.Set(ctx, transcriptNamespace, t.key(responseID), b, transcriptTTL)
	}
}

// RecordResult inspects a non-streaming Responses JSON body and saves the turn if completed.
func (t *StatelessTranscript) RecordResult(ctx context.Context, raw []byte, turn StoredTranscript) {
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return
	}
	t.recordResponse(ctx, body, turn)
}

func (t *StatelessTranscript) recordResponse(ctx context.Context, body map[string]any, turn StoredTranscript) {
	switch strVal(body["status"]) {
	case "", "completed", "incomplete":
	default:
		return
	}
	// Never index a missing output as though the assistant supplied an empty one.
	if output, ok := body["output"].([]any); ok {
		t.RecordTurn(ctx, strVal(body["id"]), turn, output)
	}
}

// SnoopFrame records only terminal responses, including SSE with an event-only type.
func (t *StatelessTranscript) SnoopFrame(ctx context.Context, frame wire.SSEFrame, turn StoredTranscript) {
	if frame.Event != "response.completed" && frame.Event != "response.incomplete" && !bytes.Contains(frame.Data, []byte("response.completed")) && !bytes.Contains(frame.Data, []byte("response.incomplete")) {
		return
	}
	var ev struct {
		Type     string
		Response map[string]any
	}
	if json.Unmarshal(frame.Data, &ev) != nil {
		return
	}
	if ev.Type == "" {
		ev.Type = frame.Event
	}
	if ev.Type == "response.completed" || ev.Type == "response.incomplete" {
		t.recordResponse(ctx, ev.Response, turn)
	}
}
