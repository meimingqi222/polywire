package store

import (
	"context"
	"math"
	"sort"
)

// SpeedSummary is the aggregate streaming-generation performance summary for a time window.
type SpeedSummary struct {
	TotalRequests         int64   `json:"totalRequests"`
	SuccessRequests       int64   `json:"successRequests"`
	ErrorRequests         int64   `json:"errorRequests"`
	StreamRequests        int64   `json:"streamRequests"`
	TTFTSamples           int64   `json:"ttftSamples"`
	SpeedSamples          int64   `json:"speedSamples"`
	OutputTokens          int64   `json:"outputTokens"`
	GenerationMs          int64   `json:"generationMs"`
	AvgTTFTMs             float64 `json:"avgTtftMs"`
	P50TTFTMs             float64 `json:"p50TtftMs"`
	P95TTFTMs             float64 `json:"p95TtftMs"`
	AvgOutputTokensPerSec float64 `json:"avgOutputTokensPerSec"`
	P05OutputTokensPerSec float64 `json:"p05OutputTokensPerSec"`
	SpeedCoverage         float64 `json:"speedCoverage"`
}

// SpeedBucket is one time-series bucket of TTFT and weighted generation throughput.
type SpeedBucket struct {
	BucketMs           int64   `json:"bucketMs"`
	Requests           int64   `json:"requests"`
	Errors             int64   `json:"errors"`
	TTFTSamples        int64   `json:"ttftSamples"`
	SpeedSamples       int64   `json:"speedSamples"`
	OutputTokens       int64   `json:"outputTokens"`
	GenerationMs       int64   `json:"generationMs"`
	AvgTTFTMs          float64 `json:"avgTtftMs"`
	OutputTokensPerSec float64 `json:"outputTokensPerSec"`
}

// SpeedGroupStats is a grouped provider/connection/account/model/protocol comparison row.
type SpeedGroupStats struct {
	Key                   string  `json:"key"`
	Label                 string  `json:"label"`
	PluginID              string  `json:"pluginId,omitempty"`
	ConnectionID          string  `json:"connectionId,omitempty"`
	ConnectionName        string  `json:"connectionName,omitempty"`
	CredentialID          string  `json:"credentialId,omitempty"`
	Model                 string  `json:"model,omitempty"`
	Protocol              string  `json:"protocol,omitempty"`
	Requests              int64   `json:"requests"`
	Errors                int64   `json:"errors"`
	SuccessRate           float64 `json:"successRate"`
	TTFTSamples           int64   `json:"ttftSamples"`
	SpeedSamples          int64   `json:"speedSamples"`
	OutputTokens          int64   `json:"outputTokens"`
	GenerationMs          int64   `json:"generationMs"`
	AvgTTFTMs             float64 `json:"avgTtftMs"`
	P95TTFTMs             float64 `json:"p95TtftMs"`
	OutputTokensPerSec    float64 `json:"outputTokensPerSec"`
	P05OutputTokensPerSec float64 `json:"p05OutputTokensPerSec"`
}

// SpeedRequestStats is a slow-streaming-request sample.
type SpeedRequestStats struct {
	TimestampMs        int64   `json:"timestampMs"`
	PluginID           string  `json:"pluginId,omitempty"`
	ConnectionID       string  `json:"connectionId,omitempty"`
	ConnectionName     string  `json:"connectionName,omitempty"`
	CredentialID       string  `json:"credentialId,omitempty"`
	Model              string  `json:"model"`
	UpstreamModel      string  `json:"upstreamModel,omitempty"`
	Protocol           string  `json:"protocol,omitempty"`
	TTFTMs             int64   `json:"ttftMs"`
	GenerationMs       int64   `json:"generationMs"`
	DurationMs         int64   `json:"durationMs"`
	OutputTokens       int     `json:"outputTokens"`
	OutputTokensPerSec float64 `json:"outputTokensPerSec"`
}

// SpeedStats is the response payload for the speed analytics endpoint.
type SpeedStats struct {
	Summary      SpeedSummary        `json:"summary"`
	Buckets      []SpeedBucket       `json:"buckets"`
	Groups       []SpeedGroupStats   `json:"groups"`
	SlowRequests []SpeedRequestStats `json:"slowRequests"`
}

type speedRow struct {
	timestampMs    int64
	pluginID       string
	connectionID   string
	connectionName string
	credentialID   string
	model          string
	upstreamModel  string
	protocol       string
	stream         bool
	statusCode     int
	outputTokens   int
	durationMs     int64
	ttftMs         int64
	firstTokenMs   int64
}

type speedAgg struct {
	requests       int64
	errors         int64
	streamReqs     int64
	ttftSamples    int64
	speedSamples   int64
	outputTokens   int64
	generationMs   int64
	ttftSum        float64
	ttfts          []float64
	speeds         []float64
	pluginID       string
	connectionID   string
	connectionName string
	credentialID   string
	model          string
	protocol       string
}

func (a *speedAgg) add(r speedRow) {
	a.requests++
	success := r.statusCode >= 200 && r.statusCode < 400
	if !success {
		a.errors++
	}
	if r.stream {
		a.streamReqs++
	}
	firstMs := effectiveFirstTokenMs(r)
	if !r.stream || !success || firstMs <= 0 {
		return
	}
	a.ttftSamples++
	a.ttftSum += float64(firstMs)
	a.ttfts = append(a.ttfts, float64(firstMs))
	genMs := r.durationMs - firstMs
	if r.outputTokens <= 0 || genMs <= 0 {
		return
	}
	a.speedSamples++
	a.outputTokens += int64(r.outputTokens)
	a.generationMs += genMs
	a.speeds = append(a.speeds, float64(r.outputTokens)*1000/float64(genMs))
}

func (a *speedAgg) finish() SpeedGroupStats {
	out := SpeedGroupStats{
		PluginID:       a.pluginID,
		ConnectionID:   a.connectionID,
		ConnectionName: a.connectionName,
		CredentialID:   a.credentialID,
		Model:          a.model,
		Protocol:       a.protocol,
		Requests:       a.requests,
		Errors:         a.errors,
		TTFTSamples:    a.ttftSamples,
		SpeedSamples:   a.speedSamples,
		OutputTokens:   a.outputTokens,
		GenerationMs:   a.generationMs,
	}
	if a.requests > 0 {
		out.SuccessRate = float64(a.requests-a.errors) * 100 / float64(a.requests)
	}
	if a.ttftSamples > 0 {
		out.AvgTTFTMs = a.ttftSum / float64(a.ttftSamples)
		out.P95TTFTMs = percentileNearestRank(a.ttfts, 95)
	}
	if a.generationMs > 0 {
		out.OutputTokensPerSec = float64(a.outputTokens) * 1000 / float64(a.generationMs)
	}
	if len(a.speeds) > 0 {
		out.P05OutputTokensPerSec = percentileNearestRank(a.speeds, 5)
	}
	return out
}

func effectiveFirstTokenMs(r speedRow) int64 {
	if r.firstTokenMs > 0 {
		return r.firstTokenMs
	}
	return r.ttftMs
}

func percentileNearestRank(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	vals := append([]float64(nil), values...)
	sort.Float64s(vals)
	if p <= 0 {
		return vals[0]
	}
	if p >= 100 {
		return vals[len(vals)-1]
	}
	idx := int(math.Ceil(p/100*float64(len(vals)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(vals) {
		idx = len(vals) - 1
	}
	return vals[idx]
}

func speedGroupKey(r speedRow, groupBy string) (key, label string) {
	switch groupBy {
	case "connection":
		label = r.connectionName
		if label == "" {
			label = r.connectionID
		}
		return "connection:" + r.connectionID, label
	case "credential", "account":
		label = r.credentialID
		if label == "" {
			label = "默认凭据"
		}
		return "credential:" + r.connectionID + ":" + r.credentialID, label
	case "model":
		label = r.model
		if r.upstreamModel != "" && r.upstreamModel != r.model {
			label += " → " + r.upstreamModel
		}
		return "model:" + r.model + ":" + r.upstreamModel, label
	case "protocol":
		return "protocol:" + r.protocol, r.protocol
	case "provider", "":
		fallthrough
	default:
		label = r.pluginID
		if label == "" {
			label = r.protocol
		}
		if label == "" {
			label = "未知来源"
		}
		key = r.pluginID
		if key == "" {
			key = r.protocol
		}
		return "provider:" + key, label
	}
}

// SpeedAnalytics computes TTFT and output-throughput analytics from persisted request logs.
// TPS is token-weighted: sum(output tokens) / sum(generation seconds), while P05 exposes
// the slow tail of individual successfully completed streaming requests.
func (s *StatsStore) SpeedAnalytics(ctx context.Context, sinceMs, bucketMs int64, groupBy string) (SpeedStats, error) {
	var result SpeedStats
	result.Buckets = []SpeedBucket{}
	result.Groups = []SpeedGroupStats{}
	result.SlowRequests = []SpeedRequestStats{}
	if s == nil {
		return result, nil
	}
	if bucketMs <= 0 {
		bucketMs = 3600_000
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT timestamp_ms, plugin_id, connection_id, connection_name, credential_id, model, upstream_model,
	protocol, stream, status_code, output_tokens, duration_ms, ttft_ms, first_token_ms
FROM request_logs
WHERE timestamp_ms >= ?
ORDER BY timestamp_ms ASC`, sinceMs)
	if err != nil {
		return result, err
	}
	defer rows.Close()

	summary := &speedAgg{}
	bucketAggs := map[int64]*speedAgg{}
	groupAggs := map[string]*speedAgg{}
	var slow []SpeedRequestStats

	for rows.Next() {
		var r speedRow
		var streamInt int
		if err := rows.Scan(
			&r.timestampMs, &r.pluginID, &r.connectionID, &r.connectionName, &r.credentialID, &r.model, &r.upstreamModel,
			&r.protocol, &streamInt, &r.statusCode, &r.outputTokens, &r.durationMs, &r.ttftMs, &r.firstTokenMs,
		); err != nil {
			return result, err
		}
		r.stream = streamInt != 0
		summary.add(r)
		bucketKey := (r.timestampMs / bucketMs) * bucketMs
		ba := bucketAggs[bucketKey]
		if ba == nil {
			ba = &speedAgg{}
			bucketAggs[bucketKey] = ba
		}
		ba.add(r)
		gkey, _ := speedGroupKey(r, groupBy)
		ga := groupAggs[gkey]
		if ga == nil {
			ga = &speedAgg{
				pluginID: r.pluginID, connectionID: r.connectionID, connectionName: r.connectionName,
				credentialID: r.credentialID, model: r.model, protocol: r.protocol,
			}
			groupAggs[gkey] = ga
		}
		ga.add(r)

		firstMs := effectiveFirstTokenMs(r)
		genMs := r.durationMs - firstMs
		if r.stream && r.statusCode >= 200 && r.statusCode < 400 && firstMs > 0 && r.outputTokens > 0 && genMs > 0 {
			slow = append(slow, SpeedRequestStats{
				TimestampMs: r.timestampMs, PluginID: r.pluginID, ConnectionID: r.connectionID,
				ConnectionName: r.connectionName, CredentialID: r.credentialID, Model: r.model,
				UpstreamModel: r.upstreamModel, Protocol: r.protocol, TTFTMs: firstMs,
				GenerationMs: genMs, DurationMs: r.durationMs, OutputTokens: r.outputTokens,
				OutputTokensPerSec: float64(r.outputTokens) * 1000 / float64(genMs),
			})
		}
	}
	if err := rows.Err(); err != nil {
		return result, err
	}

	summaryStats := summary.finish()
	result.Summary = SpeedSummary{
		TotalRequests:         summaryStats.Requests,
		SuccessRequests:       summaryStats.Requests - summaryStats.Errors,
		ErrorRequests:         summaryStats.Errors,
		StreamRequests:        summary.streamReqs,
		TTFTSamples:           summaryStats.TTFTSamples,
		SpeedSamples:          summaryStats.SpeedSamples,
		OutputTokens:          summaryStats.OutputTokens,
		GenerationMs:          summaryStats.GenerationMs,
		AvgTTFTMs:             summaryStats.AvgTTFTMs,
		P50TTFTMs:             percentileNearestRank(summary.ttfts, 50),
		P95TTFTMs:             summaryStats.P95TTFTMs,
		AvgOutputTokensPerSec: summaryStats.OutputTokensPerSec,
		P05OutputTokensPerSec: summaryStats.P05OutputTokensPerSec,
	}
	if summary.streamReqs > 0 {
		result.Summary.SpeedCoverage = float64(summaryStats.SpeedSamples) * 100 / float64(summary.streamReqs)
	}

	bucketKeys := make([]int64, 0, len(bucketAggs))
	for key := range bucketAggs {
		bucketKeys = append(bucketKeys, key)
	}
	sort.Slice(bucketKeys, func(i, j int) bool { return bucketKeys[i] < bucketKeys[j] })
	for _, key := range bucketKeys {
		a := bucketAggs[key]
		stats := a.finish()
		result.Buckets = append(result.Buckets, SpeedBucket{
			BucketMs: key, Requests: stats.Requests, Errors: stats.Errors,
			TTFTSamples: stats.TTFTSamples, SpeedSamples: stats.SpeedSamples,
			OutputTokens: stats.OutputTokens, GenerationMs: stats.GenerationMs,
			AvgTTFTMs: stats.AvgTTFTMs, OutputTokensPerSec: stats.OutputTokensPerSec,
		})
	}

	for key, a := range groupAggs {
		stats := a.finish()
		stats.Key = key
		_, stats.Label = speedGroupKey(speedRow{
			pluginID: a.pluginID, connectionID: a.connectionID, connectionName: a.connectionName,
			credentialID: a.credentialID, model: a.model, upstreamModel: "", protocol: a.protocol,
		}, groupBy)
		result.Groups = append(result.Groups, stats)
	}
	sort.Slice(result.Groups, func(i, j int) bool {
		if result.Groups[i].Requests != result.Groups[j].Requests {
			return result.Groups[i].Requests > result.Groups[j].Requests
		}
		return result.Groups[i].Label < result.Groups[j].Label
	})
	if len(result.Groups) > 100 {
		result.Groups = result.Groups[:100]
	}

	sort.Slice(slow, func(i, j int) bool {
		// Higher score is worse: one second of TTFT is weighted similarly to dropping to 25 t/s.
		si := float64(slow[i].TTFTMs)/1000 + 25/math.Max(slow[i].OutputTokensPerSec, 1)
		sj := float64(slow[j].TTFTMs)/1000 + 25/math.Max(slow[j].OutputTokensPerSec, 1)
		if si != sj {
			return si > sj
		}
		return slow[i].TimestampMs > slow[j].TimestampMs
	})
	if len(slow) > 20 {
		slow = slow[:20]
	}
	result.SlowRequests = slow
	return result, nil
}
