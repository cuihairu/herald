package store

import (
	"fmt"
	"time"
)

// APP-M4-01: the §4 statistics aggregation over the persisted delivery
// history, computed in SQL (§4.2: no Go-side full scan). Semantics are
// the APP-M3-00 contract (docs/design/history-stats-semantics.md):
// buckets split on created_at (§3 — when a task happened, not when it
// finished), edges align to wall-clock boundaries in the configured
// timezone (§4), empty buckets answer zero rather than dropping out
// (§4), and success rate divides delivered by terminal rows only, with
// zero terminal rows answering null — "no verdict yet", not 0% (§6).

// AppStatsBucket is one series bucket (§4.1 by_day): ts is the bucket
// start (unix seconds), success counts delivered, failed counts both
// failed and dead (§2 — both are the failure side, not split here).
type AppStatsBucket struct {
	TS      int64 `json:"ts"`
	Total   int   `json:"total"`
	Success int   `json:"success"`
	Failed  int   `json:"failed"`
}

// AppDeliveryStats is the §4.1 result shape: totals, the three groupings
// and the bucketed series. SuccessRate nil means zero terminal rows in
// the window (JSON null) — a fresh or all-in-flight app has no verdict,
// which is not the same as 0%.
type AppDeliveryStats struct {
	Total       int               `json:"total"`
	ByStatus    map[string]int    `json:"by_status"`
	ByProvider  map[string]int    `json:"by_provider"`
	ByLevel     map[string]int    `json:"by_level"`
	ByDay       []*AppStatsBucket `json:"by_day"`
	SuccessRate *float64          `json:"success_rate"`
}

// AppDeliveryStatsQuery scopes one aggregation: one app's rows inside
// [Since, Until), split into Bucket-wide series. Since must sit on a
// bucket edge — AlignStatsWindow produces that shape (§4); the timezone
// lives there (digest.location per M3-00 拍板 4), the division-based
// bucket index below is timezone-agnostic given an aligned start.
type AppDeliveryStatsQuery struct {
	AppID  string
	Since  time.Time
	Until  time.Time
	Bucket time.Duration
}

// AlignStatsWindow rounds the query window to §4's bucket edges: the end
// rounds UP to the current bucket boundary in loc (the next whole hour
// for hour buckets, the next local midnight for day buckets), the start
// is exactly one window back — never a rolling now-24h cut. Whole-hour
// buckets are timezone-agnostic (any offset is a whole hour); only day
// buckets move with the configured zone.
func AlignStatsWindow(now time.Time, window, bucket time.Duration, loc *time.Location) (time.Time, time.Time) {
	if loc == nil {
		loc = time.UTC
	}
	t := now.In(loc)
	var end time.Time
	if bucket >= 24*time.Hour {
		y, m, d := t.Date()
		end = time.Date(y, m, d, 0, 0, 0, 0, loc)
		for !end.After(t) {
			end = end.AddDate(0, 0, 1)
		}
	} else {
		end = t.Truncate(time.Hour)
		for !end.After(t) {
			end = end.Add(time.Hour)
		}
	}
	return end.Add(-window), end
}

// AppProviderSeries is the per-channel stacked trend behind the detail
// page (APP-M4-03): one shared bucket timeline plus, per provider, the
// per-bucket total and its failure side (failed+dead, §2 — dead rides
// with failed everywhere the UI counts failures).
type AppProviderSeries struct {
	TS     []int64          `json:"ts"`
	Total  map[string][]int `json:"total"`
	Failed map[string][]int `json:"failed"`
}

// AppFailureCount is one failure-ranking row: the provider and how many
// of its window rows ended failed or dead.
type AppFailureCount struct {
	Provider string `json:"provider"`
	Count    int    `json:"count"`
}

// statsDim runs one GROUP BY over the window. The group key comes back
// alongside its count.
func (db *DB) statsDim(dim string, where string, args []any) (map[string]int, error) {
	q := "SELECT " + dim + ", COUNT(*) FROM app_deliveries WHERE " + where +
		" GROUP BY " + dim
	rows, err := db.query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: app stats by %s: %w", dim, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var key string
		var n int64
		if err := rows.Scan(&key, &n); err != nil {
			return nil, fmt.Errorf("store: app stats by %s: %w", dim, err)
		}
		out[key] = int(n)
	}
	return out, rows.Err()
}

// AppDeliveryStats computes the §4.1 aggregation. All four groupings run
// as SQL GROUP BY over the window; the series pre-fills every bucket so
// gaps answer as zeros (§4: an empty bucket is data, not an error). The
// bucket index is integer division from the window start — created_at is
// non-negative and >= the anchor inside the WHERE, so truncation is
// floor in both dialects.
func (db *DB) AppDeliveryStats(q *AppDeliveryStatsQuery) (*AppDeliveryStats, error) {
	if q.Bucket <= 0 {
		return nil, fmt.Errorf("store: app stats: bucket must be positive")
	}
	since, until := q.Since.Unix(), q.Until.Unix()
	where := "app_id = ? AND created_at >= ? AND created_at < ?"
	dimArgs := []any{q.AppID, since, until}

	byStatus, err := db.statsDim("status", where, dimArgs)
	if err != nil {
		return nil, err
	}
	byProvider, err := db.statsDim("provider", where, dimArgs)
	if err != nil {
		return nil, err
	}
	byLevel, err := db.statsDim("level", where, dimArgs)
	if err != nil {
		return nil, err
	}

	// The series: one bucketed query with per-bucket status sums. The
	// GROUP BY carries the output alias — after placeholder rewriting
	// the SELECT and GROUP BY copies of the expression hold different
	// parameter numbers, which postgres would read as two different
	// expressions (SQLSTATE 42803); the alias is the same grouping in
	// both dialects.
	bucketSecs := int64(q.Bucket / time.Second)
	seriesArgs := []any{since, bucketSecs, q.AppID, since, until}
	seriesQ := `SELECT (created_at - ?) / ? AS bucket_idx, COUNT(*),
		SUM(CASE WHEN status = 'delivered' THEN 1 ELSE 0 END),
		SUM(CASE WHEN status = 'failed' OR status = 'dead' THEN 1 ELSE 0 END)
		FROM app_deliveries WHERE app_id = ? AND created_at >= ? AND created_at < ?
		GROUP BY bucket_idx`
	rows, err := db.query(seriesQ, seriesArgs...)
	if err != nil {
		return nil, fmt.Errorf("store: app stats series: %w", err)
	}
	defer func() { _ = rows.Close() }()
	buckets := make(map[int64]*AppStatsBucket)
	for rows.Next() {
		var idx int64
		var n, success, failed int64
		if err := rows.Scan(&idx, &n, &success, &failed); err != nil {
			return nil, fmt.Errorf("store: app stats series: %w", err)
		}
		buckets[idx] = &AppStatsBucket{
			Total:   int(n),
			Success: int(success),
			Failed:  int(failed),
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: app stats series: %w", err)
	}

	span := int64(until-since) / bucketSecs
	series := make([]*AppStatsBucket, 0, span)
	for i := int64(0); i < span; i++ {
		b, ok := buckets[i]
		if !ok {
			b = &AppStatsBucket{}
		}
		b.TS = since + i*bucketSecs
		series = append(series, b)
	}

	out := &AppDeliveryStats{
		ByStatus:   byStatus,
		ByProvider: byProvider,
		ByLevel:    byLevel,
		ByDay:      series,
	}
	for _, n := range byStatus {
		out.Total += n
	}
	// §6: the rate's denominator is terminal rows only; zero terminal
	// rows answer nil — no verdict, not 0%.
	delivered := byStatus["delivered"]
	terminal := delivered + byStatus["failed"] + byStatus["dead"]
	if terminal > 0 {
		rate := float64(delivered) / float64(terminal)
		out.SuccessRate = &rate
	}
	return out, nil
}

// AppDeliveryProviderSeries stacks the window's buckets per channel for
// the detail-page trend (APP-M4-03): one GROUP BY over (bucket,
// provider) carrying each channel's total and failed+dead count, then a
// zero-fill across the shared timeline so every provider's arrays cover
// every bucket. Providers absent from the whole window stay absent.
// The output-alias grouping mirrors AppDeliveryStats — after placeholder
// rewriting the SELECT/GROUP BY copies of the bucket expression would
// read as two expressions in postgres (SQLSTATE 42803).
func (db *DB) AppDeliveryProviderSeries(q *AppDeliveryStatsQuery) (*AppProviderSeries, error) {
	if q.Bucket <= 0 {
		return nil, fmt.Errorf("store: app stats: bucket must be positive")
	}
	since, until := q.Since.Unix(), q.Until.Unix()
	bucketSecs := int64(q.Bucket / time.Second)
	seriesQ := `SELECT (created_at - ?) / ? AS bucket_idx, provider, COUNT(*),
		SUM(CASE WHEN status = 'failed' OR status = 'dead' THEN 1 ELSE 0 END)
		FROM app_deliveries WHERE app_id = ? AND created_at >= ? AND created_at < ?
		GROUP BY bucket_idx, provider`
	rows, err := db.query(seriesQ, since, bucketSecs, q.AppID, since, until)
	if err != nil {
		return nil, fmt.Errorf("store: app stats series: %w", err)
	}
	defer func() { _ = rows.Close() }()
	type cell struct{ total, failed int }
	cells := map[string]map[int64]cell{}
	for rows.Next() {
		var idx int64
		var provider string
		var n, failed int64
		if err := rows.Scan(&idx, &provider, &n, &failed); err != nil {
			return nil, fmt.Errorf("store: app stats series: %w", err)
		}
		m := cells[provider]
		if m == nil {
			m = map[int64]cell{}
			cells[provider] = m
		}
		m[idx] = cell{int(n), int(failed)}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: app stats series: %w", err)
	}
	span := int64(until-since) / bucketSecs
	out := &AppProviderSeries{
		TS:     make([]int64, span),
		Total:  make(map[string][]int, len(cells)),
		Failed: make(map[string][]int, len(cells)),
	}
	for i := range out.TS {
		out.TS[i] = since + int64(i)*bucketSecs
	}
	for name, m := range cells {
		total := make([]int, span)
		failed := make([]int, span)
		for idx, c := range m {
			total[idx] = c.total
			failed[idx] = c.failed
		}
		out.Total[name] = total
		out.Failed[name] = failed
	}
	return out, nil
}

// AppDeliveryFailureTop ranks the window's failures (failed+dead, §2)
// per provider for the detail-page 失败 TOP card: highest count first,
// provider name ascending breaks ties so the ranking is stable across
// replicas and dialects. Both bounds must be positive — a zero limit
// would silently answer nothing, which reads as "no failures" to the UI.
func (db *DB) AppDeliveryFailureTop(q *AppDeliveryStatsQuery, limit int) ([]AppFailureCount, error) {
	if q.Bucket <= 0 {
		return nil, fmt.Errorf("store: app stats: bucket must be positive")
	}
	if limit <= 0 {
		return nil, fmt.Errorf("store: app failure top: limit must be positive")
	}
	rows, err := db.query(`SELECT provider, COUNT(*) AS failures
		FROM app_deliveries
		WHERE app_id = ? AND created_at >= ? AND created_at < ?
			AND status IN ('failed', 'dead')
		GROUP BY provider
		ORDER BY failures DESC, provider ASC
		LIMIT ?`, q.AppID, q.Since.Unix(), q.Until.Unix(), limit)
	if err != nil {
		return nil, fmt.Errorf("store: app failure top: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]AppFailureCount, 0, limit)
	for rows.Next() {
		var fc AppFailureCount
		var n int64
		if err := rows.Scan(&fc.Provider, &n); err != nil {
			return nil, fmt.Errorf("store: app failure top: %w", err)
		}
		fc.Count = int(n)
		out = append(out, fc)
	}
	return out, rows.Err()
}
