package store

import (
	"database/sql"
	"fmt"
	"time"
)

// AppEvent is one accepted trigger request (APP-M3-05, design §3.2): the
// event row lands when the dispatch face accepts the request — before the
// dedup gate decides — so a suppressed dispatch still has its event row
// and the "event present, deliveries absent" shape IS the interception
// semantics (history-stats-semantics §1/§9).
type AppEvent struct {
	ID        string    `json:"id"`
	AppID     string    `json:"app_id"`
	Kind      string    `json:"kind"`
	Target    string    `json:"target,omitempty"`
	Urgency   string    `json:"urgency,omitempty"`
	Title     string    `json:"title,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// saveAppEvent keeps the first acceptance of an event id: an integrator
// re-pushing the same outbox id finds the row already there and the dedup
// gate folding the dispatch, so the insert must not clobber the original
// acceptance stamp.
const saveAppEvent = `INSERT INTO app_events (id, app_id, kind, target, urgency, title, created_at)
	VALUES (?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(id) DO NOTHING`

// SaveAppEvent records one accepted trigger. Re-inserting a known id is a
// no-op, not an error.
func (db *DB) SaveAppEvent(e *AppEvent) error {
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}
	if _, err := db.exec(saveAppEvent,
		e.ID, e.AppID, e.Kind, e.Target, e.Urgency, e.Title, e.CreatedAt.Unix(),
	); err != nil {
		return fmt.Errorf("store: app event %s: %w", e.ID, err)
	}
	return nil
}

// AppEventByID reads one event back.
func (db *DB) AppEventByID(id string) (*AppEvent, error) {
	row := db.queryRow(`SELECT id, app_id, kind, target, urgency, title, created_at
		FROM app_events WHERE id = ?`, id)
	return scanAppEvent(row)
}

// AppEventsByApp lists an app's events, newest first — the seed of the
// §3.3 history read faces. limit <= 0 picks the design default.
func (db *DB) AppEventsByApp(appID string, limit int) ([]*AppEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := db.query(`SELECT id, app_id, kind, target, urgency, title, created_at
		FROM app_events WHERE app_id = ?
		ORDER BY created_at DESC, id DESC LIMIT ?`, appID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: app events %s: %w", appID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []*AppEvent
	for rows.Next() {
		e, err := scanAppEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// appDeliveryColumns is the shared row shape of the app_deliveries reads.
const appDeliveryColumns = `SELECT id, app_id, provider, status, level, retry_count, last_error,
	audience_id, category, source, event_id, created_at, updated_at
	FROM app_deliveries`

// scanAppDelivery shares the row shape between the by-id, by-event and
// by-filter reads. sql.ErrNoRows maps to ErrNotFound for the by-id face;
// the list faces never see it.
func scanAppDelivery(row interface{ Scan(...any) error }) (*AppDelivery, error) {
	var (
		d                    AppDelivery
		provider, status     sql.NullString
		level, lastErr       sql.NullString
		audience, category   sql.NullString
		source, evID         sql.NullString
		createdAt, updatedAt int64
	)
	if err := row.Scan(&d.ID, &d.AppID, &provider, &status, &level, &d.RetryCount,
		&lastErr, &audience, &category, &source, &evID, &createdAt, &updatedAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: app delivery scan: %w", err)
	}
	d.Provider, d.Status, d.Level, d.LastError = provider.String, status.String, level.String, lastErr.String
	d.AudienceID, d.Category, d.Source, d.EventID = audience.String, category.String, source.String, evID.String
	d.CreatedAt = time.Unix(createdAt, 0).UTC()
	d.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return &d, nil
}

// AppDeliveriesByEvent resolves one event's fanout: every delivery task
// the event folded into, linked through app_deliveries.event_id. The
// empty result is the interception answer — the event row exists, the
// dedup gate stopped it before any task was created.
func (db *DB) AppDeliveriesByEvent(appID, eventID string, limit int) ([]*AppDelivery, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := db.query(appDeliveryColumns+` WHERE app_id = ? AND event_id = ?
		ORDER BY created_at ASC, id ASC LIMIT ?`, appID, eventID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: app deliveries by event %s/%s: %w", appID, eventID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []*AppDelivery
	for rows.Next() {
		d, err := scanAppDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// scanAppEvent shares the row shape between the by-id and by-app reads.
func scanAppEvent(row interface{ Scan(...any) error }) (*AppEvent, error) {
	var (
		e                     AppEvent
		kind, target, urgency sql.NullString
		title                 sql.NullString
		createdAt             int64
	)
	if err := row.Scan(&e.ID, &e.AppID, &kind, &target, &urgency, &title, &createdAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: app event scan: %w", err)
	}
	e.Kind, e.Target, e.Urgency, e.Title = kind.String, target.String, urgency.String, title.String
	e.CreatedAt = time.Unix(createdAt, 0).UTC()
	return &e, nil
}
