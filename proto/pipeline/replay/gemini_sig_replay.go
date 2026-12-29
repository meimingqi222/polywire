package replay

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/meimingqi222/polywire/proto/ir"
)

const (
	geminiSigNamespace = "gemini-signature-replay-v1"
	geminiSigTTL       = 2 * time.Hour
)

type storedSignature struct {
	Value  string `json:"value"`
	Issuer string `json:"issuer,omitempty"`
}

type openStreamSigPart struct {
	kind      ir.PartKind
	id        string
	text      strings.Builder
	signature strings.Builder
	issuer    string
}

// GeminiSignatureReplay carries Gemini part thoughtSignatures across Chat/Messages/Responses
// clients that lack wire slots for signatures on tool_call, text, thinking, or media parts.
type GeminiSignatureReplay struct {
	store Store
	scope string
	open  map[string]*openStreamSigPart
}

func NewGeminiSignatureReplay(store Store, scope string) *GeminiSignatureReplay {
	return &GeminiSignatureReplay{
		store: store,
		scope: scope,
		open:  make(map[string]*openStreamSigPart),
	}
}

func (g *GeminiSignatureReplay) key(kind, identity string) string {
	return hashKey(g.scope, kind, identity)
}

func (g *GeminiSignatureReplay) remember(ctx context.Context, kind, identity string, sig storedSignature) {
	if g.store == nil || sig.Value == "" || identity == "" {
		return
	}
	if b, err := json.Marshal(sig); err == nil {
		g.store.Set(ctx, geminiSigNamespace, g.key(kind, identity), b, geminiSigTTL)
	}
}

func (g *GeminiSignatureReplay) lookup(ctx context.Context, kind, identity string) (storedSignature, bool) {
	if g.store == nil || identity == "" {
		return storedSignature{}, false
	}
	raw, ok := g.store.Get(ctx, geminiSigNamespace, g.key(kind, identity))
	if !ok {
		return storedSignature{}, false
	}
	var sig storedSignature
	if json.Unmarshal(raw, &sig) != nil || sig.Value == "" {
		return storedSignature{}, false
	}
	return sig, true
}

func mediaIdentity(part ir.Part) string {
	switch p := part.(type) {
	case ir.ImagePart:
		if p.Source.Type == ir.ImageSourceBase64 {
			return p.Source.MediaType + ":" + p.Source.Data
		}
		if p.Source.Type == ir.ImageSourceURL {
			return p.Source.URL
		}
	case ir.FilePart:
		if p.Source.Type == ir.FileSourceBase64 {
			return p.Source.MediaType + ":" + p.Source.Data
		}
		if p.Source.Type == ir.FileSourceURL {
			return p.Source.URL
		}
	}
	return ""
}

// RestoreRequest fills missing Gemini thoughtSignatures on historical parts from Store.
func (g *GeminiSignatureReplay) RestoreRequest(ctx context.Context, req *ir.RequestIR) *ir.RequestIR {
	if g.store == nil || req == nil {
		return req
	}
	turns := make([]ir.Turn, len(req.Turns))
	changed := false
	for ti, turn := range req.Turns {
		parts := make([]ir.Part, len(turn.Parts))
		turnChanged := false
		for pi, part := range turn.Parts {
			switch p := part.(type) {
			case ir.ToolCallPart:
				if turn.Role == ir.RoleAssistant && p.Signature == nil {
					if sig, ok := g.lookup(ctx, "call", ir.SanitizeID(p.ID)); ok {
						p.Signature = &ir.PartSignature{Value: sig.Value, By: ir.WireGemini, Issuer: sig.Issuer}
						part = p
						turnChanged = true
					}
				}
			case ir.TextPart:
				if turn.Role == ir.RoleAssistant && p.Signature == nil && p.Text != "" {
					if sig, ok := g.lookup(ctx, "text", p.Text); ok {
						p.Signature = &ir.PartSignature{Value: sig.Value, By: ir.WireGemini, Issuer: sig.Issuer}
						part = p
						turnChanged = true
					}
				}
			case ir.ThinkingPart:
				if turn.Role == ir.RoleAssistant && p.Signature == "" && p.Text != "" {
					if sig, ok := g.lookup(ctx, "thinking", p.Text); ok {
						p.Signature = sig.Value
						p.SignedText = ir.StringPtr(p.Text)
						p.Source = ir.Source{Wire: ir.WireGemini, Issuer: sig.Issuer}
						part = p
						turnChanged = true
					}
				}
			case ir.ImagePart:
				if p.Signature == nil {
					if sig, ok := g.lookup(ctx, "media", mediaIdentity(p)); ok {
						p.Signature = &ir.PartSignature{Value: sig.Value, By: ir.WireGemini, Issuer: sig.Issuer}
						part = p
						turnChanged = true
					}
				}
			case ir.FilePart:
				if p.Signature == nil {
					if sig, ok := g.lookup(ctx, "media", mediaIdentity(p)); ok {
						p.Signature = &ir.PartSignature{Value: sig.Value, By: ir.WireGemini, Issuer: sig.Issuer}
						part = p
						turnChanged = true
					}
				}
			}
			parts[pi] = part
		}
		if turnChanged {
			changed = true
			turn.Parts = parts
		}
		turns[ti] = turn
	}
	if !changed {
		return req
	}
	cp := *req
	cp.Turns = turns
	return &cp
}

// ObserveResult records all Gemini thoughtSignatures present in a non-streaming ResultIR.
func (g *GeminiSignatureReplay) ObserveResult(ctx context.Context, res *ir.ResultIR) {
	if g.store == nil || res == nil {
		return
	}
	for _, part := range res.Parts {
		switch p := part.(type) {
		case ir.ToolCallPart:
			if p.Signature != nil && p.Signature.By == ir.WireGemini {
				g.remember(ctx, "call", ir.SanitizeID(p.ID), storedSignature{Value: p.Signature.Value, Issuer: p.Signature.Issuer})
			}
		case ir.ImagePart:
			if p.Signature != nil && p.Signature.By == ir.WireGemini {
				g.remember(ctx, "media", mediaIdentity(p), storedSignature{Value: p.Signature.Value, Issuer: p.Signature.Issuer})
			}
		case ir.FilePart:
			if p.Signature != nil && p.Signature.By == ir.WireGemini {
				g.remember(ctx, "media", mediaIdentity(p), storedSignature{Value: p.Signature.Value, Issuer: p.Signature.Issuer})
			}
		case ir.TextPart:
			if p.Text != "" && p.Signature != nil && p.Signature.By == ir.WireGemini {
				g.remember(ctx, "text", p.Text, storedSignature{Value: p.Signature.Value, Issuer: p.Signature.Issuer})
			}
		case ir.ThinkingPart:
			if p.Text != "" && p.Signature != "" && p.Source.Wire == ir.WireGemini {
				g.remember(ctx, "thinking", p.Text, storedSignature{Value: p.Signature, Issuer: p.Source.Issuer})
			}
		}
	}
}

// ObserveEvent synchronously records signatures as IR StreamEvents flow through a stream.
func (g *GeminiSignatureReplay) ObserveEvent(ctx context.Context, ev ir.StreamEvent) {
	if g.store == nil {
		return
	}
	switch ev.Type {
	case ir.EventPartStart:
		switch p := ev.Part.(type) {
		case ir.ImagePart:
			if p.Signature != nil && p.Signature.By == ir.WireGemini {
				g.remember(ctx, "media", mediaIdentity(p), storedSignature{Value: p.Signature.Value, Issuer: p.Signature.Issuer})
			}
		case ir.FilePart:
			if p.Signature != nil && p.Signature.By == ir.WireGemini {
				g.remember(ctx, "media", mediaIdentity(p), storedSignature{Value: p.Signature.Value, Issuer: p.Signature.Issuer})
			}
		case ir.ToolCallPart:
			st := &openStreamSigPart{kind: ir.PartKindToolCall, id: p.ID}
			if p.Signature != nil && p.Signature.By == ir.WireGemini {
				st.signature.WriteString(p.Signature.Value)
				st.issuer = p.Signature.Issuer
				g.remember(ctx, "call", ir.SanitizeID(p.ID), storedSignature{Value: p.Signature.Value, Issuer: p.Signature.Issuer})
			}
			g.open[ev.PartID] = st
		case ir.TextPart:
			st := &openStreamSigPart{kind: ir.PartKindText}
			st.text.WriteString(p.Text)
			if p.Signature != nil && p.Signature.By == ir.WireGemini {
				st.signature.WriteString(p.Signature.Value)
				st.issuer = p.Signature.Issuer
			}
			g.open[ev.PartID] = st
		case ir.ThinkingPart:
			st := &openStreamSigPart{kind: ir.PartKindThinking}
			st.text.WriteString(p.Text)
			if p.Signature != "" && p.Source.Wire == ir.WireGemini {
				st.signature.WriteString(p.Signature)
				st.issuer = p.Source.Issuer
			}
			g.open[ev.PartID] = st
		}

	case ir.EventPartDelta:
		st, ok := g.open[ev.PartID]
		if !ok || ev.Delta == nil {
			return
		}
		switch ev.Delta.Type {
		case ir.DeltaText:
			if st.kind == ir.PartKindText {
				st.text.WriteString(ev.Delta.Text)
			}
		case ir.DeltaThinking:
			if st.kind == ir.PartKindThinking {
				st.text.WriteString(ev.Delta.Text)
			}
		case ir.DeltaSignature:
			if ev.Delta.By == "" || ev.Delta.By == ir.WireGemini {
				st.signature.WriteString(ev.Delta.Text)
				if ev.Delta.Issuer != "" {
					st.issuer = ev.Delta.Issuer
				}
			}
		}

	case ir.EventPartEnd:
		st, ok := g.open[ev.PartID]
		if !ok {
			return
		}
		delete(g.open, ev.PartID)
		sig := st.signature.String()
		if sig == "" {
			return
		}
		rec := storedSignature{Value: sig, Issuer: st.issuer}
		switch st.kind {
		case ir.PartKindToolCall:
			g.remember(ctx, "call", ir.SanitizeID(st.id), rec)
		case ir.PartKindText:
			g.remember(ctx, "text", st.text.String(), rec)
		case ir.PartKindThinking:
			g.remember(ctx, "thinking", st.text.String(), rec)
		}
	}
}
