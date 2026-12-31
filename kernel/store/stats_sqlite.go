package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

// RequestLogEntry mirrors one completed gateway request persisted asynchronously into SQLite WAL.
type RequestLogEntry struct {
	ID               int64             `json:"id,omitempty"`
	TimestampMs      int64             `json:"timestampMs"`
	UserID           string            `json:"userId,omitempty"`
	Model            string            `json:"model"`
	UpstreamModel    string            `json:"upstreamModel"`
	SourceEndpoint   string            `json:"sourceEndpoint"`
	TargetEndpoint   string            `json:"targetEndpoint"`
	ConnectionID     string            `json:"connectionId"`
	ConnectionName   string            `json:"connectionName"`
	Protocol         string            `json:"protocol"`
	PluginID         string            `json:"pluginId,omitempty"`
	CredentialID     string            `json:"credentialId"`
	Stream           bool              `json:"stream"`
	Translated       bool              `json:"translated"`
	StatusCode       int               `json:"statusCode"`
	ErrorMessage     string            `json:"errorMessage,omitempty"`
	InputTokens      int               `json:"inputTokens"`
	OutputTokens     int               `json:"outputTokens"`
	CacheReadTokens  int               `json:"cacheReadTokens"`
	CacheWriteTokens int               `json:"cacheWriteTokens"`
	DurationMs       int64             `json:"durationMs"`
	TTFTMs           int64             `json:"ttftMs,omitempty"`
	FirstTokenMs     int64             `json:"firstTokenMs,omitempty"`
	TranslationMs    int64             `json:"translationMs,omitempty"`
	RequestBody      string            `json:"requestBody,omitempty"`
	ResponseBody     string            `json:"responseBody,omitempty"`
	RequestHeaders   map[string]string `json:"requestHeaders,omitempty"`
	ResponseHeaders  map[string]string `json:"responseHeaders,omitempty"`
	BodiesTruncated  bool              `json:"bodiesTruncated,omitempty"`
}

// LogConfig controls request-log capture granularity and retention.
type LogConfig struct {
	CaptureLevel  string `json:"captureLevel"`  // "none" | "metadata" | "headers" | "full"
	RetentionDays int    `json:"retentionDays"` // 0 = keep forever
	MaxRows       int    `json:"maxRows"`       // 0 = unlimited
	MaxBodyBytes  int    `json:"maxBodyBytes"`
}

func DefaultLogConfig() LogConfig {
	return LogConfig{CaptureLevel: "metadata", RetentionDays: 7, MaxRows: 5000, MaxBodyBytes: 65536}
}

// DefaultDesktopLogConfig returns full body/header capture for interactive desktop diagnostics.
func DefaultDesktopLogConfig() LogConfig {
	return LogConfig{CaptureLevel: "full", RetentionDays: 7, MaxRows: 5000, MaxBodyBytes: 65536}
}

func (c LogConfig) Normalized() LogConfig {
	switch strings.ToLower(strings.TrimSpace(c.CaptureLevel)) {
	case "none", "metadata", "headers", "full":
		c.CaptureLevel = strings.ToLower(strings.TrimSpace(c.CaptureLevel))
	default:
		c.CaptureLevel = "metadata"
	}
	if c.RetentionDays < 0 {
		c.RetentionDays = 0
	}
	if c.RetentionDays > 365 {
		c.RetentionDays = 365
	}
	if c.MaxRows < 0 {
		c.MaxRows = 0
	}
	if c.MaxBodyBytes <= 0 {
		c.MaxBodyBytes = 65536
	}
	if c.MaxBodyBytes > 1024*1024 {
		c.MaxBodyBytes = 1024 * 1024
	}
	return c
}

// StatsOverview summarizes aggregate gateway traffic and latency metrics.
type StatsOverview struct {
	TotalRequests    int64   `json:"totalRequests"`
	SuccessRequests  int64   `json:"successRequests"`
	ErrorRequests    int64   `json:"errorRequests"`
	TranslatedCount  int64   `json:"translatedCount"`
	InputTokens      int64   `json:"inputTokens"`
	OutputTokens     int64   `json:"outputTokens"`
	CacheReadTokens  int64   `json:"cacheReadTokens"`
	CacheWriteTokens int64   `json:"cacheWriteTokens"`
	AvgDurationMs    float64 `json:"avgDurationMs"`
	AvgTTFTMs        float64 `json:"avgTtftMs"`
	AvgTranslationMs float64 `json:"avgTranslationMs"`
	DroppedWrites    int64   `json:"droppedWrites"`
}

// StatsBucket holds one time-series aggregation bucket.
type StatsBucket struct {
	BucketMs      int64   `json:"bucketMs"`
	Requests      int64   `json:"requests"`
	Errors        int64   `json:"errors"`
	InputTokens   int64   `json:"inputTokens"`
	OutputTokens  int64   `json:"outputTokens"`
	AvgDurationMs float64 `json:"avgDurationMs"`
}

// ModelStats holds per-model usage breakdown.
type ModelStats struct {
	Model         string  `json:"model"`
	Protocol      string  `json:"protocol"`
	Requests      int64   `json:"requests"`
	Errors        int64   `json:"errors"`
	InputTokens   int64   `json:"inputTokens"`
	OutputTokens  int64   `json:"outputTokens"`
	AvgDurationMs float64 `json:"avgDurationMs"`
}

// StatsStore persists usage & performance metrics asynchronously in a zero-CGO SQLite WAL database.
type StatsStore struct {
	db      *sql.DB
	writeCh chan RequestLogEntry
	flushCh chan chan struct{}
	stopCh  chan struct{}
	wg      sync.WaitGroup
	dropped atomic.Int64
	closed  atomic.Bool
	cfgMu   sync.RWMutex
	logCfg  LogConfig
}

const (
	statsChannelCapacity = 4096
	statsBatchSize       = 100
	statsFlushInterval   = 200 * time.Millisecond
)

// OpenStatsStore opens (or creates) a pure-Go SQLite WAL database at dbPath (or ":memory:")
// using DefaultLogConfig() when no persisted log_config exists yet.
func OpenStatsStore(dbPath string) (*StatsStore, error) {
	return OpenStatsStoreWithDefault(dbPath, DefaultLogConfig())
}

// OpenStatsStoreWithDefault opens (or creates) a pure-Go SQLite WAL database and uses
// defaultCfg when no log_config has been saved to gateway_settings yet.
func OpenStatsStoreWithDefault(dbPath string, defaultCfg LogConfig) (*StatsStore, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, fmt.Errorf("create stats db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	// Single writer pool prevents SQLITE_BUSY contention while allowing WAL concurrent reads.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pragmas := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA synchronous=NORMAL;`,
		`PRAGMA busy_timeout=5000;`,
		`PRAGMA temp_store=MEMORY;`,
		`PRAGMA cache_size=-4000;`, // ~4MB page cache ceiling
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}

	schema := `
CREATE TABLE IF NOT EXISTS request_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	timestamp_ms INTEGER NOT NULL,
	user_id TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL,
	upstream_model TEXT NOT NULL DEFAULT '',
	source_endpoint TEXT NOT NULL,
	target_endpoint TEXT NOT NULL,
	connection_id TEXT NOT NULL DEFAULT '',
	connection_name TEXT NOT NULL DEFAULT '',
	protocol TEXT NOT NULL DEFAULT '',
	plugin_id TEXT NOT NULL DEFAULT '',
	credential_id TEXT NOT NULL DEFAULT '',
	stream INTEGER NOT NULL DEFAULT 0,
	translated INTEGER NOT NULL DEFAULT 0,
	status_code INTEGER NOT NULL,
	error_message TEXT NOT NULL DEFAULT '',
	input_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	ttft_ms INTEGER NOT NULL DEFAULT 0,
	first_token_ms INTEGER NOT NULL DEFAULT 0,
	translation_ms INTEGER NOT NULL DEFAULT 0,
	request_body TEXT NOT NULL DEFAULT '',
	response_body TEXT NOT NULL DEFAULT '',
	request_headers TEXT NOT NULL DEFAULT '',
	response_headers TEXT NOT NULL DEFAULT '',
	bodies_truncated INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_request_logs_ts ON request_logs(timestamp_ms DESC);
CREATE INDEX IF NOT EXISTS idx_request_logs_model ON request_logs(model, timestamp_ms DESC);
CREATE TABLE IF NOT EXISTS gateway_settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT ''
);
`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init stats schema: %w", err)
	}
	// Migrate older databases that predate body/header capture columns.
	for col, ddl := range map[string]string{
		"plugin_id":        "ALTER TABLE request_logs ADD COLUMN plugin_id TEXT NOT NULL DEFAULT ''",
		"first_token_ms":   "ALTER TABLE request_logs ADD COLUMN first_token_ms INTEGER NOT NULL DEFAULT 0",
		"request_body":     "ALTER TABLE request_logs ADD COLUMN request_body TEXT NOT NULL DEFAULT ''",
		"response_body":    "ALTER TABLE request_logs ADD COLUMN response_body TEXT NOT NULL DEFAULT ''",
		"request_headers":  "ALTER TABLE request_logs ADD COLUMN request_headers TEXT NOT NULL DEFAULT ''",
		"response_headers": "ALTER TABLE request_logs ADD COLUMN response_headers TEXT NOT NULL DEFAULT ''",
		"bodies_truncated": "ALTER TABLE request_logs ADD COLUMN bodies_truncated INTEGER NOT NULL DEFAULT 0",
	} {
		_ = col
		_, _ = db.Exec(ddl)
	}
	logCfg := defaultCfg.Normalized()
	var rawCfg string
	if err := db.QueryRow(`SELECT value FROM gateway_settings WHERE key = 'log_config'`).Scan(&rawCfg); err == nil && rawCfg != "" {
		var loaded LogConfig
		if json.Unmarshal([]byte(rawCfg), &loaded) == nil {
			logCfg = loaded.Normalized()
		}
	}

	s := &StatsStore{
		logCfg:  logCfg,
		db:      db,
		writeCh: make(chan RequestLogEntry, statsChannelCapacity),
		flushCh: make(chan chan struct{}, 8),
		stopCh:  make(chan struct{}),
	}
	s.wg.Add(1)
	go s.writerLoop()
	return s, nil
}

// Record enqueues one request metric asynchronously. Never blocks the hot data plane.
func (s *StatsStore) Record(entry RequestLogEntry) {
	if s == nil || s.closed.Load() {
		return
	}
	if entry.TimestampMs == 0 {
		entry.TimestampMs = time.Now().UnixMilli()
	}
	select {
	case s.writeCh <- entry:
	default:
		s.dropped.Add(1)
	}
}

// Flush waits until all currently enqueued entries have been committed to SQLite.
func (s *StatsStore) Flush(ctx context.Context) error {
	if s == nil || s.closed.Load() {
		return nil
	}
	ack := make(chan struct{})
	select {
	case s.flushCh <- ack:
	case <-ctx.Done():
		return ctx.Err()
	case <-s.stopCh:
		return nil
	}
	select {
	case <-ack:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close flushes remaining queued batches, checkpoints WAL, and closes the database.
func (s *StatsStore) Close() error {
	if s == nil {
		return nil
	}
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	close(s.stopCh)
	s.wg.Wait()
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(PASSIVE);`)
	return s.db.Close()
}

func (s *StatsStore) writerLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(statsFlushInterval)
	defer ticker.Stop()

	batch := make([]RequestLogEntry, 0, statsBatchSize)
	commit := func() {
		if len(batch) == 0 {
			return
		}
		_ = s.insertBatch(batch)
		batch = batch[:0]
	}

	for {
		select {
		case entry := <-s.writeCh:
			batch = append(batch, entry)
			if len(batch) >= statsBatchSize {
				commit()
			}
		case <-ticker.C:
			commit()
		case ack := <-s.flushCh:
			for {
				select {
				case entry := <-s.writeCh:
					batch = append(batch, entry)
					if len(batch) >= statsBatchSize {
						commit()
					}
				default:
					commit()
					close(ack)
					goto nextIter
				}
			}
		case <-s.stopCh:
			for {
				select {
				case entry := <-s.writeCh:
					batch = append(batch, entry)
					if len(batch) >= statsBatchSize {
						commit()
					}
				default:
					commit()
					return
				}
			}
		}
	nextIter:
	}
}

func (s *StatsStore) insertBatch(batch []RequestLogEntry) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`
INSERT INTO request_logs (
	timestamp_ms, user_id, model, upstream_model, source_endpoint, target_endpoint,
	connection_id, connection_name, protocol, plugin_id, credential_id, stream, translated,
	status_code, error_message, input_tokens, output_tokens, cache_read_tokens,
	cache_write_tokens, duration_ms, ttft_ms, first_token_ms, translation_ms,
	request_body, response_body, request_headers, response_headers, bodies_truncated
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()

	for _, e := range batch {
		if _, err := stmt.Exec(
			e.TimestampMs, e.UserID, e.Model, e.UpstreamModel, e.SourceEndpoint, e.TargetEndpoint,
			e.ConnectionID, e.ConnectionName, e.Protocol, e.PluginID, e.CredentialID, boolToInt(e.Stream), boolToInt(e.Translated),
			e.StatusCode, e.ErrorMessage, e.InputTokens, e.OutputTokens, e.CacheReadTokens,
			e.CacheWriteTokens, e.DurationMs, e.TTFTMs, e.FirstTokenMs, e.TranslationMs,
			e.RequestBody, e.ResponseBody, encodeHeaderMap(e.RequestHeaders), encodeHeaderMap(e.ResponseHeaders), boolToInt(e.BodiesTruncated),
		); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Overview returns aggregate counts and average latencies since sinceMs (0 = all time).
func (s *StatsStore) Overview(ctx context.Context, sinceMs int64) (StatsOverview, error) {
	var ov StatsOverview
	ov.DroppedWrites = s.dropped.Load()
	if s == nil {
		return ov, nil
	}
	row := s.db.QueryRowContext(ctx, `
SELECT
	COUNT(*),
	COALESCE(SUM(CASE WHEN status_code >= 200 AND status_code < 400 THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN status_code >= 400 OR status_code = 0 THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(translated), 0),
	COALESCE(SUM(input_tokens), 0),
	COALESCE(SUM(output_tokens), 0),
	COALESCE(SUM(cache_read_tokens), 0),
	COALESCE(SUM(cache_write_tokens), 0),
	COALESCE(AVG(duration_ms), 0),
	COALESCE(AVG(CASE WHEN ttft_ms > 0 THEN ttft_ms END), 0),
	COALESCE(AVG(CASE WHEN translated = 1 THEN translation_ms END), 0)
FROM request_logs
WHERE timestamp_ms >= ?`, sinceMs)

	err := row.Scan(
		&ov.TotalRequests, &ov.SuccessRequests, &ov.ErrorRequests, &ov.TranslatedCount,
		&ov.InputTokens, &ov.OutputTokens, &ov.CacheReadTokens, &ov.CacheWriteTokens,
		&ov.AvgDurationMs, &ov.AvgTTFTMs, &ov.AvgTranslationMs,
	)
	return ov, err
}

// Timeseries aggregates requests and tokens into fixed time buckets.
func (s *StatsStore) Timeseries(ctx context.Context, sinceMs, bucketMs int64) ([]StatsBucket, error) {
	if s == nil {
		return nil, nil
	}
	if bucketMs <= 0 {
		bucketMs = 3600_000 // 1 hour default
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT
	(timestamp_ms / ?) * ? AS bucket_ms,
	COUNT(*),
	COALESCE(SUM(CASE WHEN status_code >= 400 OR status_code = 0 THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(input_tokens), 0),
	COALESCE(SUM(output_tokens), 0),
	COALESCE(AVG(duration_ms), 0)
FROM request_logs
WHERE timestamp_ms >= ?
GROUP BY bucket_ms
ORDER BY bucket_ms ASC`, bucketMs, bucketMs, sinceMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []StatsBucket
	for rows.Next() {
		var b StatsBucket
		if err := rows.Scan(&b.BucketMs, &b.Requests, &b.Errors, &b.InputTokens, &b.OutputTokens, &b.AvgDurationMs); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	if out == nil {
		out = []StatsBucket{}
	}
	return out, rows.Err()
}

// ModelBreakdown returns per-model request and token totals since sinceMs.
func (s *StatsStore) ModelBreakdown(ctx context.Context, sinceMs int64) ([]ModelStats, error) {
	if s == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT
	model,
	protocol,
	COUNT(*) AS reqs,
	COALESCE(SUM(CASE WHEN status_code >= 400 OR status_code = 0 THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(input_tokens), 0),
	COALESCE(SUM(output_tokens), 0),
	COALESCE(AVG(duration_ms), 0)
FROM request_logs
WHERE timestamp_ms >= ?
GROUP BY model, protocol
ORDER BY reqs DESC
LIMIT 100`, sinceMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ModelStats
	for rows.Next() {
		var ms ModelStats
		if err := rows.Scan(&ms.Model, &ms.Protocol, &ms.Requests, &ms.Errors, &ms.InputTokens, &ms.OutputTokens, &ms.AvgDurationMs); err != nil {
			return nil, err
		}
		out = append(out, ms)
	}
	if out == nil {
		out = []ModelStats{}
	}
	return out, rows.Err()
}

// RecentLogs returns the most recent persisted request logs (newest first).
func (s *StatsStore) RecentLogs(ctx context.Context, limit int) ([]RequestLogEntry, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT
	id, timestamp_ms, user_id, model, upstream_model, source_endpoint, target_endpoint,
	connection_id, connection_name, protocol, plugin_id, credential_id, stream, translated,
	status_code, error_message, input_tokens, output_tokens, cache_read_tokens,
	cache_write_tokens, duration_ms, ttft_ms, first_token_ms, translation_ms,
	request_body, response_body, request_headers, response_headers, bodies_truncated
FROM request_logs
ORDER BY id DESC
LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []RequestLogEntry
	for rows.Next() {
		var e RequestLogEntry
		var streamInt, transInt, truncInt int
		var reqHeadersRaw, respHeadersRaw string
		if err := rows.Scan(
			&e.ID, &e.TimestampMs, &e.UserID, &e.Model, &e.UpstreamModel, &e.SourceEndpoint, &e.TargetEndpoint,
			&e.ConnectionID, &e.ConnectionName, &e.Protocol, &e.PluginID, &e.CredentialID, &streamInt, &transInt,
			&e.StatusCode, &e.ErrorMessage, &e.InputTokens, &e.OutputTokens, &e.CacheReadTokens,
			&e.CacheWriteTokens, &e.DurationMs, &e.TTFTMs, &e.FirstTokenMs, &e.TranslationMs,
			&e.RequestBody, &e.ResponseBody, &reqHeadersRaw, &respHeadersRaw, &truncInt,
		); err != nil {
			return nil, err
		}
		e.Stream = streamInt != 0
		e.Translated = transInt != 0
		e.BodiesTruncated = truncInt != 0
		e.RequestHeaders = decodeHeaderMap(reqHeadersRaw)
		e.ResponseHeaders = decodeHeaderMap(respHeadersRaw)
		out = append(out, e)
	}
	if out == nil {
		out = []RequestLogEntry{}
	}
	return out, rows.Err()
}

func encodeHeaderMap(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	b, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(b)
}

func decodeHeaderMap(raw string) map[string]string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var m map[string]string
	if json.Unmarshal([]byte(raw), &m) != nil {
		return nil
	}
	return m
}

// LogConfig returns the active request-log capture/retention configuration.
func (s *StatsStore) LogConfig() LogConfig {
	if s == nil {
		return DefaultLogConfig()
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.logCfg.Normalized()
}

// SetLogConfig persists a new capture/retention configuration and prunes existing rows immediately.
func (s *StatsStore) SetLogConfig(ctx context.Context, cfg LogConfig) error {
	if s == nil {
		return nil
	}
	cfg = cfg.Normalized()
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO gateway_settings(key, value) VALUES('log_config', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(b)); err != nil {
		return err
	}
	s.cfgMu.Lock()
	s.logCfg = cfg
	s.cfgMu.Unlock()
	return s.PruneLogs(ctx)
}

// PruneLogs deletes request logs older than the configured retention window and enforces MaxRows.
func (s *StatsStore) PruneLogs(ctx context.Context) error {
	if s == nil {
		return nil
	}
	cfg := s.LogConfig()
	if cfg.RetentionDays > 0 {
		cutoff := time.Now().Add(-time.Duration(cfg.RetentionDays) * 24 * time.Hour).UnixMilli()
		if _, err := s.db.ExecContext(ctx, `DELETE FROM request_logs WHERE timestamp_ms < ?`, cutoff); err != nil {
			return err
		}
	}
	if cfg.MaxRows > 0 {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM request_logs WHERE id NOT IN (SELECT id FROM request_logs ORDER BY id DESC LIMIT ?)`, cfg.MaxRows); err != nil {
			return err
		}
	}
	return nil
}
