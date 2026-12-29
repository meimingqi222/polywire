package ingress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/meimingqi222/polywire/kernel/dispatch"
	"github.com/meimingqi222/polywire/kernel/security"
	"github.com/meimingqi222/polywire/proto/pipeline/replay"
	"github.com/meimingqi222/polywire/proto/wire"
	"github.com/meimingqi222/polywire/proto/wire/responses"
	"github.com/meimingqi222/polywire/proto/wire/sse"
)

type responseSocket struct {
	server  *Server
	conn    *websocket.Conn
	ctx     context.Context
	user    string
	history *replay.StatelessTranscript
	headers http.Header
}

func (s *Server) handleResponsesWS(w http.ResponseWriter, r *http.Request, p security.Principal) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(32 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	// A private bounded store releases all turns on disconnect and never sends
	// store:false content to the configured HTTP replay backend.
	socket := responseSocket{
		server:  s,
		conn:    conn,
		ctx:     ctx,
		user:    p.UserID,
		headers: sanitizeForwardedHeaders(r.Header),
		history: replay.NewStatelessTranscript(replay.NewMemoryStore(0, 0), "socket"),
	}
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	// A single reader detects disconnects even during generation. Each stream
	// executes in FIFO order. Bound both named streams and total queued payloads.
	lanes := make(map[string]chan []byte)
	queued := make(chan struct{}, 8)
	for {
		typ, b, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			_ = conn.Close(websocket.StatusUnsupportedData, "expected JSON text")
			return
		}
		var meta struct {
			StreamID *string `json:"stream_id"`
		}
		if json.Unmarshal(b, &meta) != nil || (meta.StreamID != nil && !streamIDPattern.MatchString(*meta.StreamID)) {
			if err := (&socketTurn{responseSocket: &socket}).invalid("invalid JSON or stream_id"); err != nil {
				return
			}
			continue
		}
		key := ""
		if meta.StreamID != nil {
			key = *meta.StreamID
		}
		lane := lanes[key]
		if lane == nil {
			if len(lanes) >= 32 {
				t := socketTurn{responseSocket: &socket, streamID: key}
				if err := t.invalid("too many streams"); err != nil {
					return
				}
				continue
			}
			lane = make(chan []byte, cap(queued))
			lanes[key] = lane
			workers.Go(func() {
				for {
					select {
					case <-ctx.Done():
						return
					case raw := <-lane:
						<-queued
						if ctx.Err() != nil {
							return
						}
						if err := socket.turn(s.engine, key, raw); err != nil {
							cancel()
							return
						}
					}
				}
			})
		}
		select {
		case queued <- struct{}{}:
			lane <- b
		default:
			_ = conn.Close(websocket.StatusPolicyViolation, "too many queued turns")
			return
		}
	}
}

var streamIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,256}$`)

type socketTurn struct {
	*responseSocket
	streamID string
	parser   *sse.Parser
	terminal bool
}

func (ws *responseSocket) turn(engine *dispatch.Engine, streamID string, raw []byte) error {
	t := socketTurn{responseSocket: ws, streamID: streamID, parser: sse.NewParser()}
	var payload map[string]json.RawMessage
	var meta struct {
		Type, Model string
		Generate    *bool
	}
	if json.Unmarshal(raw, &payload) != nil || json.Unmarshal(raw, &meta) != nil {
		return t.invalid("invalid JSON request")
	}
	if meta.Type != "response.create" || meta.Model == "" {
		return t.invalid("expected response.create with a model")
	}
	delete(payload, "type")
	delete(payload, "generate")
	delete(payload, "stream_id")
	payload["stream"] = json.RawMessage("true")
	body, err := json.Marshal(payload)
	if err != nil {
		return t.invalid("invalid payload")
	}
	// A warmup establishes local input history without invoking the model.
	if meta.Generate != nil && !*meta.Generate {
		h := ws.history
		_, turn, _, err := h.ExpandRequest(ws.ctx, body)
		if err != nil {
			return t.failure(err)
		}
		id := responses.NewResponseID()
		h.RecordTurn(ws.ctx, id, turn, nil)
		resp := map[string]any{"id": id, "object": "response", "created_at": time.Now().Unix(), "model": meta.Model, "status": "in_progress", "output": []any{}}
		if err := t.send(map[string]any{"type": "response.created", "sequence_number": 0, "response": resp}); err != nil {
			return err
		}
		resp["status"] = "completed"
		return t.send(map[string]any{"type": "response.completed", "sequence_number": 1, "response": resp})
	}
	dreq := &dispatch.Request{
		SourceEndpoint:   "responses",
		Model:            meta.Model,
		RawBody:          body,
		Stream:           true,
		UserID:           ws.user,
		SocketHistory:    ws.history,
		ForwardedHeaders: ws.headers,
	}
	if ws.server != nil {
		ws.server.applyLogCapture(dreq)
	}
	res, err := engine.Dispatch(ws.ctx, dreq)
	if err != nil {
		return t.failure(err)
	}
	defer res.Close()
	if !res.Stream {
		var obj map[string]any
		if json.Unmarshal(res.Body, &obj) != nil || obj == nil {
			return t.failure(errors.New("invalid upstream response"))
		}
		kind := "response.completed"
		if obj["status"] == "incomplete" || obj["status"] == "failed" {
			kind = "response." + obj["status"].(string)
		}
		return t.send(map[string]any{"type": kind, "response": obj, "sequence_number": 0})
	}
	err = res.StreamWrite(&t, nil)
	if err == nil {
		err = t.frames(t.parser.Flush())
	}
	if t.terminal {
		return nil
	}
	if err == nil {
		err = errors.New("upstream closed before a terminal response event")
	}
	return t.failure(err)
}

func (t *socketTurn) invalid(msg string) error {
	return t.send(map[string]any{"type": "error", "status": 400, "error": map[string]any{"type": "invalid_request_error", "message": msg}})
}

func (t *socketTurn) failure(err error) error {
	status, detail := inferenceError(err)
	return t.send(map[string]any{"type": "error", "status": status, "error": detail})
}

func (t *socketTurn) send(event map[string]any) error {
	if t.streamID != "" {
		event["stream_id"] = t.streamID
	}
	b, err := json.Marshal(event)
	if err != nil {
		return err
	}
	return t.writeText(b)
}

func (t *socketTurn) writeText(b []byte) error {
	ctx, cancel := context.WithTimeout(t.ctx, 30*time.Second)
	defer cancel()
	return t.conn.Write(ctx, websocket.MessageText, b)
}

func (t *socketTurn) Write(b []byte) (int, error) {
	if err := t.frames(t.parser.Feed(b)); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (t *socketTurn) frames(frames []wire.SSEFrame) error {
	for _, frame := range frames {
		data := bytes.TrimSpace(frame.Data)
		if t.terminal || len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
			continue
		}
		var ev struct{ Type string }
		if json.Unmarshal(data, &ev) != nil {
			return errors.New("invalid upstream response event")
		}
		missingType := ev.Type == ""
		if missingType {
			ev.Type = frame.Event
		}
		if ev.Type == "" {
			continue
		}
		if t.streamID != "" || missingType {
			var obj map[string]json.RawMessage
			if json.Unmarshal(data, &obj) != nil || obj == nil {
				return errors.New("invalid upstream response event")
			}
			obj["type"], _ = json.Marshal(ev.Type)
			if t.streamID != "" {
				obj["stream_id"], _ = json.Marshal(t.streamID)
			}
			data, _ = json.Marshal(obj)
		}
		if err := t.writeText(data); err != nil {
			return err
		}
		switch ev.Type {
		case "response.completed", "response.incomplete", "response.failed", "error":
			t.terminal = true
		}
	}
	return nil
}
