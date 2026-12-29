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
