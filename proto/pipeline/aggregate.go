package pipeline

import (
	"strings"

	"github.com/meimingqi222/polywire/proto/ir"
)

type aggPart struct {
	id     string
	kind   ir.PartKind
	part   ir.Part
	text   strings.Builder
	sig    strings.Builder
	sigBy  ir.Wire
	sigIss string
	args   strings.Builder
	sealed *ir.SealedReasoning
}

// StreamAggregator folds a sequence of IR StreamEvents into a complete ResultIR
// while preserving exact part ordering (thinking, visible text, tool calls, images).
// Completely synchronous and goroutine-free.
type StreamAggregator struct {
	id        string
	model     string
	source    ir.Source
	createdAt int64
	order     []string
	byID      map[string]*aggPart
	usage     *ir.Usage
	stop      *ir.Stop
	status    ir.ResultStatus
	errInfo   *ir.ErrorInfo
}

func NewStreamAggregator() *StreamAggregator {
	return &StreamAggregator{
		byID: make(map[string]*aggPart),
	}
}

func (a *StreamAggregator) Consume(ev ir.StreamEvent) {
	switch ev.Type {
	case ir.EventMessageStart:
		if ev.ID != "" {
			a.id = ev.ID
		}
		if ev.Model != "" {
			a.model = ev.Model
		}
		if ev.Source != nil {
			a.source = *ev.Source
		}
		a.createdAt = ev.CreatedAt

	case ir.EventPartStart:
		if ev.Part == nil {
			return
		}
		ap := &aggPart{
			id:   ev.PartID,
			kind: ev.Part.PartKind(),
			part: ev.Part,
		}
		switch p := ev.Part.(type) {
		case ir.TextPart:
			ap.text.WriteString(p.Text)
		case ir.ThinkingPart:
			ap.text.WriteString(p.Text)
			ap.sig.WriteString(p.Signature)
			ap.sealed = p.Sealed
		case ir.ToolCallPart:
			ap.args.WriteString(p.Arguments)
		}
		a.order = append(a.order, ev.PartID)
		a.byID[ev.PartID] = ap

	case ir.EventPartDelta:
		ap, ok := a.byID[ev.PartID]
		if !ok || ev.Delta == nil {
			return
		}
		switch ev.Delta.Type {
		case ir.DeltaText, ir.DeltaThinking:
			ap.text.WriteString(ev.Delta.Text)
		case ir.DeltaSignature:
			ap.sig.WriteString(ev.Delta.Text)
			if ev.Delta.By != "" {
				ap.sigBy = ev.Delta.By
			}
			if ev.Delta.Issuer != "" {
				ap.sigIss = ev.Delta.Issuer
			}
		case ir.DeltaSealed:
			ap.sealed = ev.Delta.Sealed
		case ir.DeltaToolArguments:
			ap.args.WriteString(ev.Delta.Text)
		}

	case ir.EventUsage:
		if ev.Usage != nil {
			merged := ir.MergeUsage(a.usage, *ev.Usage)
			a.usage = &merged
		}

	case ir.EventMessageEnd:
		if ev.Stop != nil {
			a.stop = ev.Stop
		}
		if ev.Status != "" {
			a.status = ev.Status
		}

	case ir.EventError:
		a.errInfo = ev.Error
		a.status = ir.StatusFailed
	}
}

// Result materializes the folded ResultIR.
func (a *StreamAggregator) Result() *ir.ResultIR {
	parts := make([]ir.Part, 0, len(a.order))
	for _, id := range a.order {
		ap := a.byID[id]
		switch p := ap.part.(type) {
		case ir.TextPart:
			p.Text = ap.text.String()
			if sig := ap.sig.String(); sig != "" {
				by := ap.sigBy
				if by == "" {
					by = a.source.Wire
				}
				p.Signature = &ir.PartSignature{Value: sig, By: by, Issuer: ap.sigIss}
			}
			parts = append(parts, p)
		case ir.ThinkingPart:
			p.Text = ap.text.String()
			p.Sealed = ap.sealed
			if sig := ap.sig.String(); sig != "" {
				p.Signature = sig
				p.SignedText = ir.StringPtr(p.Text)
			}
			parts = append(parts, p)
		case ir.ToolCallPart:
			p.Arguments = ap.args.String()
			if sig := ap.sig.String(); sig != "" {
				by := ap.sigBy
				if by == "" {
					by = a.source.Wire
				}
				p.Signature = &ir.PartSignature{Value: sig, By: by, Issuer: ap.sigIss}
			}
			parts = append(parts, p)
		default:
			parts = append(parts, ap.part)
		}
	}
	status := a.status
	if status == "" {
		status = ir.StatusCompleted
	}
	return &ir.ResultIR{
		ID:        a.id,
		Model:     a.model,
		Source:    a.source,
		Parts:     parts,
		Stop:      a.stop,
		Usage:     a.usage,
		Status:    status,
		Error:     a.errInfo,
		CreatedAt: a.createdAt,
	}
}
