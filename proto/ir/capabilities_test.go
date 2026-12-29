package ir

import (
	"encoding/json"
	"testing"
)

func TestPlanTranslationCoreRules(t *testing.T) {
	t.Run("rejects json_object on messages", func(t *testing.T) {
		req := &RequestIR{
			Model:  "claude-sonnet-4",
			Source: Source{Wire: WireChat},
			Turns:  []Turn{{Role: RoleUser, Parts: []Part{TextPart{Text: "hi"}}}},
			Generation: &GenerationOptions{
				TextFormat: &TextFormat{Type: TextFormatJSONObject},
			},
		}
		plan := PlanTranslation(req, TargetProfile{Wire: WireMessages})
		if plan.Accepted {
			t.Fatalf("expected rejection for json_object on messages")
		}
		if len(plan.Losses.Records) != 1 || plan.Losses.Records[0].ReasonCode != "structured_output_unsupported" {
			t.Fatalf("unexpected losses: %+v", plan.Losses.Records)
		}
	})

	t.Run("reposition tool result image on chat", func(t *testing.T) {
		req := &RequestIR{
			Model:  "gpt-5",
			Source: Source{Wire: WireMessages},
			Turns: []Turn{{
				Role: RoleTool,
				Parts: []Part{ToolResultPart{
					CallID: "call_1",
					Content: []ToolResultContent{
						ImagePart{Source: ImageSource{Type: ImageSourceBase64, MediaType: "image/png", Data: "AAAA"}},
					},
				}},
			}},
		}
		plan := PlanTranslation(req, TargetProfile{Wire: WireChat})
		if !plan.Accepted {
			t.Fatalf("expected chat to accept tool result image with transform")
		}
		if len(plan.Losses.Records) != 1 || plan.Losses.Records[0].Action != LossTransform || plan.Losses.Records[0].ReasonCode != "tool_image_repositioned" {
			t.Fatalf("unexpected losses: %+v", plan.Losses.Records)
		}
	})

	t.Run("rejects cross-issuer file_id", func(t *testing.T) {
		req := &RequestIR{
			Model:  "gpt-5",
			Source: Source{Wire: WireResponses},
			Turns: []Turn{{
				Role: RoleUser,
				Parts: []Part{FilePart{
					Source: FileSource{Type: FileSourceFileID, FileID: "file_123", Issuer: "conn_a"},
				}},
			}},
		}
		plan := PlanTranslation(req, TargetProfile{Wire: WireResponses, Issuer: "conn_b"})
		if plan.Accepted {
			t.Fatalf("expected cross-issuer file_id to be rejected")
		}
		planSame := PlanTranslation(req, TargetProfile{Wire: WireResponses, Issuer: "conn_a"})
		if !planSame.Accepted {
			t.Fatalf("expected same-issuer file_id to be accepted, got %+v", planSame.Losses)
		}
	})

	t.Run("responses supported efforts injected via TargetProfile", func(t *testing.T) {
		req := &RequestIR{
			Model:  "gpt-5.4",
			Source: Source{Wire: WireChat},
			Turns:  []Turn{{Role: RoleUser, Parts: []Part{TextPart{Text: "hi"}}}},
			Generation: &GenerationOptions{
				Reasoning: &ReasoningOptions{Effort: "xhigh"},
			},
		}
		planDefault := PlanTranslation(req, TargetProfile{Wire: WireResponses})
		if planDefault.Accepted {
			t.Fatalf("expected xhigh rejected when model does not advertise it")
		}
		planAdvertised := PlanTranslation(req, TargetProfile{
			Wire:             WireResponses,
			SupportedEfforts: []string{"low", "medium", "high", "xhigh"},
		})
		if !planAdvertised.Accepted {
			t.Fatalf("expected xhigh accepted when advertised, got %+v", planAdvertised.Losses)
		}
	})

	t.Run("deepseek replayReasoningText keeps thinking text without signature", func(t *testing.T) {
		req := &RequestIR{
			Model:  "deepseek-reasoner",
			Source: Source{Wire: WireMessages},
			Turns: []Turn{{
				Role: RoleAssistant,
				Parts: []Part{ThinkingPart{
					Text:      "thought",
					Signature: "sig_abc",
					Source:    Source{Wire: WireMessages, Issuer: "conn_claude"},
				}},
			}},
		}
		plan := PlanTranslation(req, TargetProfile{
			Wire:                WireResponses,
			Issuer:              "conn_deepseek",
			ReplayReasoningText: true,
		})
		if !plan.Accepted {
			t.Fatalf("expected accepted")
		}
		if len(plan.Losses.Records) != 1 || plan.Losses.Records[0].Action != LossTransform || plan.Losses.Records[0].ReasonCode != "signature_not_replayed" {
			t.Fatalf("unexpected losses: %+v", plan.Losses.Records)
		}
	})

	t.Run("web search rejects on chat without orchestration, transforms with orchestration", func(t *testing.T) {
		req := &RequestIR{
			Model:      "gpt-5",
			Source:     Source{Wire: WireMessages},
			Turns:      []Turn{{Role: RoleUser, Parts: []Part{TextPart{Text: "news"}}}},
			Generation: &GenerationOptions{WebSearch: true},
		}
		if PlanTranslation(req, TargetProfile{Wire: WireChat}).Accepted {
			t.Fatalf("expected web_search rejected on plain chat")
		}
		plan := PlanTranslation(req, TargetProfile{Wire: WireChat, OrchestratedWebSearch: true})
		if !plan.Accepted || len(plan.Losses.Records) != 1 || plan.Losses.Records[0].ReasonCode != "web_search_orchestrated" {
			t.Fatalf("expected orchestrated transform, got %+v", plan)
		}
	})
}

func TestProvenanceStoreConflictAndReplay(t *testing.T) {
	store := NewMemoryProvenanceStore(16, 4096)
	store.RememberSignatureOrigin("sig_1", WireMessages, "conn_a")
	origin, ok := store.LookupSignatureOrigin("sig_1")
	if !ok || origin.Wire != WireMessages || origin.Issuer != "conn_a" {
		t.Fatalf("expected stored origin, got %+v %v", origin, ok)
	}
	// Conflicting issuer must forget the ambiguous signature
	store.RememberSignatureOrigin("sig_1", WireMessages, "conn_b")
	if _, ok := store.LookupSignatureOrigin("sig_1"); ok {
		t.Fatalf("expected ambiguous signature to be evicted")
	}

	// Canonical JSON key equivalence for sealed blocks
	s1 := &SealedReasoning{By: WireResponses, Issuer: "conn_x", Payload: json.RawMessage(`{"b":2,"a":1}`)}
	s2 := &SealedReasoning{By: WireResponses, Payload: json.RawMessage(`{"a":1,"b":2}`)}
	store.RememberSealedOrigin(s1)
	recovered := WithSealedIssuer(store, s2)
	if recovered.Issuer != "conn_x" {
		t.Fatalf("expected recovered issuer conn_x, got %q", recovered.Issuer)
	}
	if !SealedReplayable(recovered, WireResponses, "conn_x") || SealedReplayable(recovered, WireResponses, "conn_y") {
		t.Fatalf("unexpected SealedReplayable outcome")
	}
}

func TestOptAndExtra(t *testing.T) {
	type sample struct {
		Name    string      `json:"name,omitempty"`
		Content Opt[string] `json:"content,omitempty"`
		Extra   ExtraFields `json:"-"`
	}
	var s sample
	known := map[string]struct{}{"name": {}, "content": {}}
	err := UnmarshalWithExtra([]byte(`{"name":"a","content":null,"vendor_x":123}`), &s, known, &s.Extra)
	if err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if !s.Content.Set || !s.Content.Null {
		t.Fatalf("expected explicit null content, got %+v", s.Content)
	}
	if string(s.Extra["vendor_x"]) != "123" {
		t.Fatalf("expected unknown key preserved, got %+v", s.Extra)
	}
}

func TestSanitizeID(t *testing.T) {
	if got := SanitizeID("valid-id_123"); got != "valid-id_123" {
		t.Fatalf("valid id modified: %q", got)
	}
	got := SanitizeID("call_abc:123")
	if got == "call_abc:123" || got == "" {
		t.Fatalf("invalid id not sanitized: %q", got)
	}
	// Must be deterministic
	if got != SanitizeID("call_abc:123") {
		t.Fatalf("SanitizeID not deterministic")
	}
}

func TestMergeUsage(t *testing.T) {
	est := Usage{Source: UsageSourceEstimated, InputTokens: IntPtr(100)}
	pendingZero := Usage{Source: UsageSourceReported, UsagePending: BoolPtr(true), InputTokens: IntPtr(0)}
	m1 := MergeUsage(&est, pendingZero)
	if m1.UsagePending == nil || !*m1.UsagePending || intVal(m1.InputTokens) != 0 {
		t.Fatalf("expected pending zero to supersede estimate: %+v", m1)
	}
	final := Usage{Source: UsageSourceReported, InputTokens: IntPtr(120), OutputTokens: IntPtr(45)}
	m2 := MergeUsage(&m1, final)
	if m2.UsagePending != nil || intVal(m2.InputTokens) != 120 || intVal(m2.OutputTokens) != 45 {
		t.Fatalf("expected final counts to clear pending: %+v", m2)
	}
	// Late pending snapshot must not overwrite reported counts
	m3 := MergeUsage(&m2, pendingZero)
	if intVal(m3.InputTokens) != 120 || intVal(m3.OutputTokens) != 45 {
		t.Fatalf("late pending overwrote reported usage: %+v", m3)
	}
}
