package conformance_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/meimingqi222/polywire/proto/ir"
	"github.com/meimingqi222/polywire/proto/pipeline"
	"github.com/meimingqi222/polywire/proto/wire"
)

type requestFixture struct {
	Name    string  `json:"name"`
	Source  ir.Wire `json:"source"`
	Target  ir.Wire `json:"target"`
	Options struct {
		Issuer                      string `json:"issuer"`
		Stream                      *bool  `json:"stream"`
		ReplayReasoningText         bool   `json:"replay_reasoning_text"`
		OrchestratedWebSearch       bool   `json:"orchestrated_web_search"`
		PreserveHistoricalReasoning bool   `json:"preserve_historical_reasoning"`
	} `json:"options"`
	Input        json.RawMessage `json:"input"`
	ExpectedPlan struct {
		Accepted    bool `json:"accepted"`
		LossActions []struct {
			Feature string `json:"feature"`
			Action  string `json:"action"`
			Reason  string `json:"reason"`
		} `json:"loss_actions"`
	} `json:"expected_plan"`
	ExpectedOutput json.RawMessage `json:"expected_output"`
}

type responseFixture struct {
	Name           string          `json:"name"`
	Source         ir.Wire         `json:"source"`
	Target         ir.Wire         `json:"target"`
	Upstream       json.RawMessage `json:"upstream"`
	ExpectedOutput json.RawMessage `json:"expected_output"`
}

func normalizeJSON(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("invalid json %s: %v", string(raw), err)
	}
	return stripNilMapEntries(v)
}

func stripNilMapEntries(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			// Keep explicit nulls on fields where null is semantically distinct
			if val == nil && k != "content" && k != "stop_sequence" && k != "logprobs" && k != "finish_reason" {
				continue
			}
			out[k] = stripNilMapEntries(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = stripNilMapEntries(item)
		}
		return out
	default:
		return v
	}
}

func TestConformanceRequestsAgainstTSBaseline(t *testing.T) {
	files, err := filepath.Glob("fixtures/request/*.json")
	if err != nil {
		t.Fatalf("glob failed: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no request golden fixtures found")
	}

	tr := pipeline.NewDefaultTranslator(nil, nil)

	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var fx requestFixture
		if err := json.Unmarshal(raw, &fx); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}

		t.Run(fx.Name, func(t *testing.T) {
			preserve := fx.Options.PreserveHistoricalReasoning
			res, err := tr.TranslateRequest(pipeline.TranslateRequestParams{
				Source:                 fx.Source,
				Target:                 fx.Target,
				RawPayload:             fx.Input,
				Stream:                 fx.Options.Stream,
				PreserveHistorical:     &preserve,
				DisableAutoPromptCache: true, // Raw codec equivalence test against TS encode*
				TargetProfile: ir.TargetProfile{
					Wire:                  fx.Target,
					Issuer:                fx.Options.Issuer,
					ReplayReasoningText:   fx.Options.ReplayReasoningText,
					OrchestratedWebSearch: fx.Options.OrchestratedWebSearch,
				},
			})

			if !fx.ExpectedPlan.Accepted {
				if err == nil {
					t.Fatalf("expected rejection, but translation succeeded with: %s", string(res.EncodedPayload))
				}
				if !wire.IsPayloadUnsupported(err) {
					t.Fatalf("expected ErrPayloadUnsupported, got %T: %v", err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected translation error: %v", err)
			}

			// Verify plan losses match TS baseline
			if len(res.Plan.Losses.Records) != len(fx.ExpectedPlan.LossActions) {
				t.Fatalf("loss count mismatch:\ngot:  %+v\nwant: %+v", res.Plan.Losses.Records, fx.ExpectedPlan.LossActions)
			}
			for i, wantLoss := range fx.ExpectedPlan.LossActions {
				gotLoss := res.Plan.Losses.Records[i]
				if gotLoss.Feature != wantLoss.Feature || string(gotLoss.Action) != wantLoss.Action || string(gotLoss.Reason) != wantLoss.Reason {
					t.Fatalf("loss[%d] mismatch:\ngot:  %+v\nwant: %+v", i, gotLoss, wantLoss)
				}
			}

			gotNorm := normalizeJSON(t, res.EncodedPayload)
			wantNorm := normalizeJSON(t, fx.ExpectedOutput)
			if !reflect.DeepEqual(gotNorm, wantNorm) {
				gotPretty, _ := json.MarshalIndent(gotNorm, "", "  ")
				wantPretty, _ := json.MarshalIndent(wantNorm, "", "  ")
				t.Fatalf("encoded payload mismatch against TS baseline:\n--- GOT (Go) ---\n%s\n--- WANT (TS) ---\n%s", gotPretty, wantPretty)
			}
		})
	}
}

func TestConformanceResponsesAgainstTSBaseline(t *testing.T) {
	files, err := filepath.Glob("fixtures/response/*.json")
	if err != nil {
		t.Fatalf("glob failed: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no response golden fixtures found")
	}

	tr := pipeline.NewDefaultTranslator(nil, nil)

	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var fx responseFixture
		if err := json.Unmarshal(raw, &fx); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}

		t.Run(fx.Name, func(t *testing.T) {
			encoded, _, err := tr.TranslateResult(fx.Source, fx.Target, fx.Upstream, nil, nil, "")
			if err != nil {
				t.Fatalf("translate result failed: %v", err)
			}
			gotNorm := normalizeJSON(t, encoded)
			wantNorm := normalizeJSON(t, fx.ExpectedOutput)
			normalizeDynamicResponseFields(t, gotNorm, wantNorm)
			if !reflect.DeepEqual(gotNorm, wantNorm) {
				gotPretty, _ := json.MarshalIndent(gotNorm, "", "  ")
				wantPretty, _ := json.MarshalIndent(wantNorm, "", "  ")
				t.Fatalf("encoded response mismatch against TS baseline:\n--- GOT (Go) ---\n%s\n--- WANT (TS) ---\n%s", gotPretty, wantPretty)
			}
		})
	}
}

// normalizeDynamicResponseFields normalizes wall-clock generated timestamps (verifying non-zero)
// and allows intentional Go strict-superset fields (e.g. preserving completion_tokens_details.reasoning_tokens
// when translating Responses -> Chat).
func normalizeDynamicResponseFields(t *testing.T, got, want any) {
	t.Helper()
	gm, ok1 := got.(map[string]any)
	wm, ok2 := want.(map[string]any)
	if !ok1 || !ok2 {
		return
	}
	for _, tsKey := range []string{"created", "created_at"} {
		gv, gok := gm[tsKey].(float64)
		wv, wok := wm[tsKey].(float64)
		if gok && wok && gv > 1700000000 && wv > 1700000000 && gv != wv {
			gm[tsKey] = float64(1700000001)
			wm[tsKey] = float64(1700000001)
		}
	}
	if gu, ok := gm["usage"].(map[string]any); ok {
		if wu, ok := wm["usage"].(map[string]any); ok {
			if _, hasGo := gu["completion_tokens_details"]; hasGo {
				if _, hasTS := wu["completion_tokens_details"]; !hasTS {
					delete(gu, "completion_tokens_details")
				}
			}
		}
	}
}

type streamFixture struct {
	Name           string  `json:"name"`
	Source         ir.Wire `json:"source"`
	Target         ir.Wire `json:"target"`
	Model          string  `json:"model"`
	UpstreamFrames []struct {
		Event string `json:"event"`
		Data  string `json:"data"`
	} `json:"upstream_frames"`
	ExpectedSemantic struct {
		Text      string `json:"text"`
		Thinking  string `json:"thinking"`
		ToolCalls []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"tool_calls"`
		StopReason   string `json:"stop_reason"`
		InputTokens  int    `json:"input_tokens"`
		OutputTokens int    `json:"output_tokens"`
	} `json:"expected_semantic"`
}

func TestConformanceStreamsAgainstTSBaseline(t *testing.T) {
	files, err := filepath.Glob("fixtures/stream/*.json")
	if err != nil {
		t.Fatalf("glob stream fixtures: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("no stream golden fixtures found")
	}

	tr := pipeline.NewDefaultTranslator(nil, nil)

	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var fx streamFixture
		if err := json.Unmarshal(raw, &fx); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}

		t.Run(fx.Name, func(t *testing.T) {
			st, err := tr.NewStreamTranslator(fx.Source, fx.Target, &pipeline.TranslatedRequest{
				RequestIR: &ir.RequestIR{Model: fx.Model},
			}, nil, "")
			if err != nil {
				t.Fatalf("new stream translator: %v", err)
			}

			var outFrames []wire.SSEFrame
			for _, f := range fx.UpstreamFrames {
				produced, err := st.Feed(wire.SSEFrame{Event: f.Event, Data: []byte(f.Data)})
				if err != nil {
					t.Fatalf("feed failed: %v", err)
				}
				outFrames = append(outFrames, produced...)
			}
			tail, err := st.Flush()
			if err != nil {
				t.Fatalf("flush failed: %v", err)
			}
			outFrames = append(outFrames, tail...)

			// Decode produced source-wire SSE frames back through source decoder + aggregator
			srcCodec, ok := tr.Codec(fx.Source)
			if !ok {
				t.Fatalf("missing source codec %s", fx.Source)
			}
			dec := srcCodec.NewStreamDecoder(wire.ResultDecodeOptions{Model: fx.Model})
			agg := pipeline.NewStreamAggregator()
			for _, f := range outFrames {
				evs, err := dec.Feed(f)
				if err != nil {
					t.Fatalf("re-decode frame failed: %v", err)
				}
				for _, ev := range evs {
					agg.Consume(ev)
				}
			}
			tailEvs, _ := dec.Flush()
			for _, ev := range tailEvs {
				agg.Consume(ev)
			}
			folded := agg.Result()

			var gotText, gotThinking string
			var gotTools []struct {
				ID        string `json:"id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			}
			for _, p := range folded.Parts {
				switch part := p.(type) {
				case ir.TextPart:
					gotText += part.Text
				case ir.ThinkingPart:
					gotThinking += part.Text
				case ir.ToolCallPart:
					gotTools = append(gotTools, struct {
						ID        string `json:"id"`
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					}{ID: part.ID, Name: part.Name, Arguments: part.Arguments})
				}
			}

			if gotText != fx.ExpectedSemantic.Text {
				t.Fatalf("stream text mismatch: got %q want %q", gotText, fx.ExpectedSemantic.Text)
			}
			if gotThinking != fx.ExpectedSemantic.Thinking {
				t.Fatalf("stream thinking mismatch: got %q want %q", gotThinking, fx.ExpectedSemantic.Thinking)
			}
			if len(gotTools) != len(fx.ExpectedSemantic.ToolCalls) {
				t.Fatalf("stream tool_calls mismatch: got %+v want %+v", gotTools, fx.ExpectedSemantic.ToolCalls)
			}
			for i := range gotTools {
				if gotTools[i] != fx.ExpectedSemantic.ToolCalls[i] {
					t.Fatalf("tool_call[%d] mismatch: got %+v want %+v", i, gotTools[i], fx.ExpectedSemantic.ToolCalls[i])
				}
			}
			gotStop := ""
			if folded.Stop != nil {
				gotStop = string(folded.Stop.Reason)
			}
			if gotStop != fx.ExpectedSemantic.StopReason {
				t.Fatalf("stop_reason mismatch: got %q want %q", gotStop, fx.ExpectedSemantic.StopReason)
			}
			gotIn, gotOut := 0, 0
			if folded.Usage != nil {
				if folded.Usage.InputTokens != nil {
					gotIn = *folded.Usage.InputTokens
				}
				if folded.Usage.OutputTokens != nil {
					gotOut = *folded.Usage.OutputTokens
				}
			}
			if gotIn != fx.ExpectedSemantic.InputTokens || gotOut != fx.ExpectedSemantic.OutputTokens {
				t.Fatalf("usage mismatch: got in=%d out=%d, want in=%d out=%d", gotIn, gotOut, fx.ExpectedSemantic.InputTokens, fx.ExpectedSemantic.OutputTokens)
			}
		})
	}
}
