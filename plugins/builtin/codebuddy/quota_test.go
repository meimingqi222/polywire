package codebuddy

import (
	"testing"
)

func TestParseCodebuddySummaryCredits(t *testing.T) {
	data := map[string]any{
		"IsPaidUser": true,
		"CreditGroups": []any{
			map[string]any{"Kind": "plan_base", "CycleTotalCapacity": float64(500), "CycleUsedCapacity": float64(100)},
			map[string]any{"Kind": "extra", "CycleTotalCapacity": float64(1000), "CycleRemainCapacity": float64(900)},
		},
	}
	snap := parseCodebuddySummary(data)
	if snap == nil || snap.Allowance == nil || len(snap.Allowance.Windows) == 0 {
		t.Fatalf("expected summary windows, got %+v", snap)
	}
	w := snap.Allowance.Windows[0]
	if w.ID != "credits" || w.Total == nil || *w.Total != 1500 || w.Remaining == nil || *w.Remaining != 1300 {
		t.Fatalf("unexpected credits window: %+v", w)
	}
	if snap.Details["plan"] != "Pro" {
		t.Fatalf("expected Pro plan, got %+v", snap.Details)
	}
}

func TestParseCodebuddyLegacyResource(t *testing.T) {
	data := map[string]any{
		"Response": map[string]any{
			"Data": map[string]any{
				"TotalDosage": float64(1000),
				"Accounts": []any{
					map[string]any{"CapacitySize": float64(1000), "CapacityRemain": float64(600), "CapacityUsed": float64(400)},
				},
			},
		},
	}
	snap := parseCodebuddyResource(data)
	if snap == nil || snap.Allowance == nil || len(snap.Allowance.Windows) != 1 {
		t.Fatalf("expected legacy window, got %+v", snap)
	}
	w := snap.Allowance.Windows[0]
	if *w.Remaining != 600 || *w.Total != 1000 || *w.Used != 0.4 {
		t.Fatalf("unexpected legacy window: %+v", w)
	}
}
