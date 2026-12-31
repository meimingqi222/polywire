package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestSQLiteStatsStoreAsyncBatchingAndQueries(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "stats.db")
	st, err := OpenStatsStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStatsStore failed: %v", err)
	}
	defer st.Close()

	now := time.Now().UnixMilli()
	st.Record(RequestLogEntry{
		TimestampMs:    now - 1000,
		Model:          "claude-sonnet-4-6",
		UpstreamModel:  "claude-sonnet-4-6",
		SourceEndpoint: "messages",
		TargetEndpoint: "messages",
		Protocol:       "claude-native",
		StatusCode:     200,
		InputTokens:    1000,
		OutputTokens:   200,
		DurationMs:     450,
		TTFTMs:         120,
	})
	st.Record(RequestLogEntry{
		TimestampMs:    now,
		Model:          "gpt-5.4",
		UpstreamModel:  "gpt-5.4",
		SourceEndpoint: "chat",
		TargetEndpoint: "responses",
		Protocol:       "codex-native",
		Translated:     true,
		StatusCode:     200,
		InputTokens:    500,
		OutputTokens:   100,
		DurationMs:     300,
		TranslationMs:  2,
	})
	st.Record(RequestLogEntry{
		TimestampMs:    now,
		Model:          "gpt-5.4",
		SourceEndpoint: "chat",
		TargetEndpoint: "responses",
		Protocol:       "codex-native",
		StatusCode:     429,
		ErrorMessage:   "rate limited",
		DurationMs:     50,
	})

	ctx := context.Background()
	if err := st.Flush(ctx); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}

	ov, err := st.Overview(ctx, now-10_000)
	if err != nil {
		t.Fatalf("Overview failed: %v", err)
	}
	if ov.TotalRequests != 3 || ov.SuccessRequests != 2 || ov.ErrorRequests != 1 || ov.TranslatedCount != 1 {
		t.Fatalf("unexpected overview: %+v", ov)
	}
	if ov.InputTokens != 1500 || ov.OutputTokens != 300 {
		t.Fatalf("unexpected tokens: %+v", ov)
	}

	models, err := st.ModelBreakdown(ctx, 0)
	if err != nil || len(models) != 2 {
		t.Fatalf("ModelBreakdown failed: len=%d err=%v", len(models), err)
	}

	buckets, err := st.Timeseries(ctx, now-60_000, 60_000)
	if err != nil || len(buckets) == 0 {
		t.Fatalf("Timeseries failed: buckets=%+v err=%v", buckets, err)
	}

	logs, err := st.RecentLogs(ctx, 10)
	if err != nil || len(logs) != 3 {
		t.Fatalf("RecentLogs failed: len=%d err=%v", len(logs), err)
	}
}

func TestSpeedAnalyticsUsesFirstTokenAndWeightedThroughput(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "stats.db")
	st, err := OpenStatsStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStatsStore failed: %v", err)
	}
	defer st.Close()

	now := time.Now().UnixMilli()
	st.Record(RequestLogEntry{
		TimestampMs: now - 1000, PluginID: "claude", ConnectionID: "conn-a", ConnectionName: "Claude A",
		CredentialID: "cred-a", Model: "sonnet", UpstreamModel: "claude-sonnet", Protocol: "claude-native",
		Stream: true, StatusCode: 200, OutputTokens: 100, DurationMs: 1100, TTFTMs: 50, FirstTokenMs: 100,
	})
	st.Record(RequestLogEntry{
		TimestampMs: now - 500, PluginID: "claude", ConnectionID: "conn-a", ConnectionName: "Claude A",
		CredentialID: "cred-a", Model: "sonnet", UpstreamModel: "claude-sonnet", Protocol: "claude-native",
		Stream: true, StatusCode: 200, OutputTokens: 20, DurationMs: 2200, TTFTMs: 150, FirstTokenMs: 200,
	})
	st.Record(RequestLogEntry{
		TimestampMs: now - 400, PluginID: "codex", Model: "gpt", Protocol: "codex-native",
		Stream: true, StatusCode: 200, OutputTokens: 0, DurationMs: 900, FirstTokenMs: 100,
	})
	st.Record(RequestLogEntry{
		TimestampMs: now - 300, PluginID: "codex", Model: "gpt", Protocol: "codex-native",
		Stream: true, StatusCode: 500, OutputTokens: 10, DurationMs: 400, FirstTokenMs: 100,
	})
	st.Record(RequestLogEntry{
		TimestampMs: now - 200, PluginID: "codex", Model: "gpt", Protocol: "codex-native",
		Stream: false, StatusCode: 200, OutputTokens: 1000, DurationMs: 1000,
	})

	ctx := context.Background()
	if err := st.Flush(ctx); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}
	stats, err := st.SpeedAnalytics(ctx, now-10_000, 60_000, "provider")
	if err != nil {
		t.Fatalf("SpeedAnalytics failed: %v", err)
	}
	if stats.Summary.TotalRequests != 5 || stats.Summary.StreamRequests != 4 || stats.Summary.TTFTSamples != 3 {
		t.Fatalf("unexpected summary counts: %+v", stats.Summary)
	}
	if stats.Summary.SpeedSamples != 2 || stats.Summary.OutputTokens != 120 || stats.Summary.GenerationMs != 3000 {
		t.Fatalf("unexpected speed sample totals: %+v", stats.Summary)
	}
	if got := stats.Summary.AvgOutputTokensPerSec; got < 39.9 || got > 40.1 {
		t.Fatalf("weighted TPS should be 40, got %v", got)
	}
	if got := stats.Summary.AvgTTFTMs; got < 133.2 || got > 133.4 {
		t.Fatalf("avg TTFT should use firstTokenMs, got %v", got)
	}
	if stats.Summary.P05OutputTokensPerSec != 10 {
		t.Fatalf("P05 slow tail should be 10 t/s, got %v", stats.Summary.P05OutputTokensPerSec)
	}
	if len(stats.Groups) != 2 {
		t.Fatalf("expected two provider groups, got %+v", stats.Groups)
	}
	var claudeGroup *SpeedGroupStats
	for i := range stats.Groups {
		if stats.Groups[i].PluginID == "claude" {
			claudeGroup = &stats.Groups[i]
		}
	}
	if claudeGroup == nil || claudeGroup.Requests != 2 || claudeGroup.OutputTokensPerSec != 40 {
		t.Fatalf("unexpected provider groups: %+v", stats.Groups)
	}
	if len(stats.SlowRequests) != 2 {
		t.Fatalf("expected only valid stream samples in slow list, got %+v", stats.SlowRequests)
	}
}
