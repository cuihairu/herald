package store

import (
	"database/sql"
	"fmt"
	"strconv"
	"time"

	"github.com/cuihairu/herald/core/brief"
)

// APP-M5-01/02: the store half of the briefing engine (app-platform §5)
// — the briefing targets, the per-window aggregation through the M4
// stats faces, the failure ranking and the dedup-gated event count —
// plus the collector adapter that hands the core/brief loop its
// snapshots, the per-app switch and the send dedup ledger (APP-M5-02).

// briefTopErrors caps the rendered failure ranking (§5.2 shows a short
// list, not the full tail).
const briefTopErrors = 5

// briefBucket is the series granularity handed to AppDeliveryStats.
// The briefing reads only the totals and groupings, but the M4 face
// computes its series on the same call, so the window rides as one
// full-day bucket (the weekly window rides as seven).
const briefBucket = 24 * time.Hour

// BriefApps lists the briefing targets: enabled apps with the per-app
// switch on (§4 brief_enabled, default on), joined to the owner's
// username — the audience-registry key the sender resolves channels
// through (APP-M5-02). The bare boolean column is a truthy WHERE in
// both dialects, so no TRUE/1 literal needs translating. Stable app_id
// order keeps sends deterministic.
func (db *DB) BriefApps() ([]brief.AppRef, error) {
	rows, err := db.query(`SELECT a.app_id, a.display_name, u.username FROM apps a
		JOIN users u ON u.user_id = a.owner_user_id
		WHERE a.status = 'enabled' AND a.brief_enabled
		ORDER BY a.app_id`)
	if err != nil {
		return nil, fmt.Errorf("store: brief apps: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []brief.AppRef{}
	for rows.Next() {
		var a brief.AppRef
		if err := rows.Scan(&a.AppID, &a.DisplayName, &a.Owner); err != nil {
			return nil, fmt.Errorf("store: brief apps: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AppBriefRef loads one app's briefing ref and its switch state — the
// preview face must render for a brief-disabled app too (checking the
// switch is how an owner decides to re-enable). ErrNotFound when the
// id is unknown.
func (db *DB) AppBriefRef(appID string) (brief.AppRef, bool, error) {
	var a brief.AppRef
	var on bool
	err := db.queryRow(`SELECT a.app_id, a.display_name, u.username, a.brief_enabled FROM apps a
		JOIN users u ON u.user_id = a.owner_user_id
		WHERE a.app_id = ?`, appID).Scan(&a.AppID, &a.DisplayName, &a.Owner, &on)
	if err != nil {
		if err == sql.ErrNoRows {
			return brief.AppRef{}, false, ErrNotFound
		}
		return brief.AppRef{}, false, fmt.Errorf("store: app brief ref: %w", err)
	}
	return a, on, nil
}

// SetAppBriefEnabled flips the per-app briefing switch (§5.3). The
// engine picks the new value up on its next BriefApps pass — no runtime
// registry rides along. ErrNotFound when the id is unknown.
func (db *DB) SetAppBriefEnabled(appID string, on bool) error {
	res, err := db.exec(`UPDATE apps SET brief_enabled = ? WHERE app_id = ?`, on, appID)
	if err != nil {
		return fmt.Errorf("store: set brief enabled: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set brief enabled: rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ClaimAppBrief records one app×window delivery attempt and reports
// whether this caller owns the window: the insert-or-ignore against the
// (app_id, window_until) uniqueness is the send dedup ledger (APP-M5-02
// — a repeated trigger, be it a second replica or a manual re-fire,
// lands on the existing row and gets false). Status distinguishes an
// actual send from a skipped one (owner unbound); detail carries the
// skip diagnosis.
func (db *DB) ClaimAppBrief(appID string, until time.Time, mode, status, detail string) (bool, error) {
	id := appID + "@" + strconv.FormatInt(until.Unix(), 10)
	var res sql.Result
	var err error
	if db.dialect == DialectPostgres {
		res, err = db.exec(`INSERT INTO app_briefs
			(id, app_id, window_until, mode, status, detail, sent_at)
			VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			id, appID, until.Unix(), mode, status, detail, time.Now().Unix())
	} else {
		res, err = db.exec(`INSERT OR IGNORE INTO app_briefs
			(id, app_id, window_until, mode, status, detail, sent_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, appID, until.Unix(), mode, status, detail, time.Now().Unix())
	}
	if err != nil {
		return false, fmt.Errorf("store: claim brief: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: claim brief: rows affected: %w", err)
	}
	return n == 1, nil
}

// AppDeliveryErrorTop ranks the window's failure rows (failed+dead, §2)
// by raw last_error per provider: identical messages merge — the common
// case, the same upstream refusing the same way — and distinct ones
// rank individually. Count descending, provider then message ascending
// breaking ties, so the order is stable across replicas and dialects.
// The errclass vocabulary rides the error chain and is not persisted,
// so this merges by captured text; class-based merging waits for an
// error_class column on the history rows.
func (db *DB) AppDeliveryErrorTop(q *AppDeliveryStatsQuery, limit int) ([]brief.ErrorRow, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: app error top: limit must be positive")
	}
	rows, err := db.query(`SELECT provider, last_error, COUNT(*) AS failures
		FROM app_deliveries
		WHERE app_id = ? AND created_at >= ? AND created_at < ?
			AND status IN ('failed', 'dead')
		GROUP BY provider, last_error
		ORDER BY failures DESC, provider ASC, last_error ASC
		LIMIT ?`, q.AppID, q.Since.Unix(), q.Until.Unix(), limit)
	if err != nil {
		return nil, fmt.Errorf("store: app error top: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]brief.ErrorRow, 0, limit)
	for rows.Next() {
		var e brief.ErrorRow
		var msg sql.NullString
		var n int64
		if err := rows.Scan(&e.Provider, &msg, &n); err != nil {
			return nil, fmt.Errorf("store: app error top: %w", err)
		}
		e.LastError = msg.String
		e.Count = int(n)
		out = append(out, e)
	}
	return out, rows.Err()
}

// AppSuppressedEvents counts the window's events that produced no
// deliveries — the M3-05 dedup gate's interceptions (an event row
// exists, the dispatch never happened), the 简报's 去重拦下 tally.
func (db *DB) AppSuppressedEvents(appID string, since, until time.Time) (int, error) {
	var n int64
	err := db.queryRow(`SELECT COUNT(*) FROM app_events e
		WHERE e.app_id = ? AND e.created_at >= ? AND e.created_at < ?
			AND NOT EXISTS (SELECT 1 FROM app_deliveries d WHERE d.event_id = e.id)`,
		appID, since.Unix(), until.Unix()).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: brief suppressed: %w", err)
	}
	return int(n), nil
}

// StoreCollector adapts the store to the briefing loop (core/brief
// Collector): targets from BriefApps, each window's snapshot from the
// M4 stats face plus the two briefing-specific tallies, and the
// comparator window's total when the caller asks for the trend line.
type StoreCollector struct {
	DB *DB
}

// Apps returns the briefing targets.
func (c StoreCollector) Apps() ([]brief.AppRef, error) {
	return c.DB.BriefApps()
}

// Collect aggregates one app's window into a briefing snapshot. Mode is
// not set here — the loop stamps it from its spec, so one collector
// serves both the daily and the weekly schedule.
func (c StoreCollector) Collect(app brief.AppRef, win brief.Window, prev *brief.Window) (brief.Snapshot, error) {
	cur, err := c.DB.AppDeliveryStats(&AppDeliveryStatsQuery{
		AppID: app.AppID, Since: win.Since, Until: win.Until, Bucket: briefBucket})
	if err != nil {
		return brief.Snapshot{}, fmt.Errorf("store: brief collect: %w", err)
	}
	suppressed, err := c.DB.AppSuppressedEvents(app.AppID, win.Since, win.Until)
	if err != nil {
		return brief.Snapshot{}, fmt.Errorf("store: brief collect: %w", err)
	}
	errs, err := c.DB.AppDeliveryErrorTop(&AppDeliveryStatsQuery{
		AppID: app.AppID, Since: win.Since, Until: win.Until}, briefTopErrors)
	if err != nil {
		return brief.Snapshot{}, fmt.Errorf("store: brief collect: %w", err)
	}
	snap := brief.Snapshot{
		App:        app,
		Win:        win,
		Total:      cur.Total,
		Delivered:  cur.ByStatus["delivered"],
		Rate:       cur.SuccessRate,
		Failed:     cur.ByStatus["failed"] + cur.ByStatus["dead"],
		Suppressed: suppressed,
		Providers:  brief.ProviderCounts(cur.ByProvider),
		Errors:     errs,
	}
	if prev != nil {
		p, err := c.DB.AppDeliveryStats(&AppDeliveryStatsQuery{
			AppID: app.AppID, Since: prev.Since, Until: prev.Until, Bucket: briefBucket})
		if err != nil {
			return brief.Snapshot{}, fmt.Errorf("store: brief collect: %w", err)
		}
		snap.Prev = &brief.Prev{Win: *prev, Total: p.Total}
	}
	return snap, nil
}
