package store

import (
	"fmt"
	"strings"
	"time"

	"github.com/cuihairu/herald/core/deliverystore"
)

// AppDelivery is the terminal-state snapshot persisted to app_deliveries
// (design §3.2): the persisted subset of deliverystore.Delivery — the
// columns the table keeps. Only terminal rows land here (APP-M3-01); the
// in-memory store stays the hot window for mid-flight queries.
type AppDelivery struct {
	ID         string    `json:"id"`
	AppID      string    `json:"app_id"`
	Provider   string    `json:"provider"`
	Status     string    `json:"status"`
	Level      string    `json:"level,omitempty"`
	RetryCount int       `json:"retry_count"`
	LastError  string    `json:"last_error,omitempty"`
	AudienceID string    `json:"audience_id,omitempty"`
	Category   string    `json:"category,omitempty"`
	Source     string    `json:"source,omitempty"`
	EventID    string    `json:"event_id,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// appSourcePrefix is the dispatch face's namespace stamp ("app:<name>",
// §13.3). For store-backed apps the registry name is the generated app_id
// (the loader registers RuntimeApp{Name: row.AppID}), so the strip below
// yields the apps.app_id the console queries join on.
const appSourcePrefix = "app:"

// AppDeliveryFromStore projects a state-machine record onto the persisted
// shape. Deliveries carrying no app namespace (plain /notify traffic) have
// no app-platform history to land in — nil says "not persistable".
func AppDeliveryFromStore(d *deliverystore.Delivery) *AppDelivery {
	if d == nil || !strings.HasPrefix(d.Source, appSourcePrefix) {
		return nil
	}
	out := &AppDelivery{
		ID:         d.ID,
		AppID:      strings.TrimPrefix(d.Source, appSourcePrefix),
		Provider:   d.Provider,
		Status:     d.Status,
		Level:      d.Level,
		RetryCount: d.RetryCount,
		LastError:  d.LastError,
		AudienceID: d.AudienceID,
		Category:   d.Category,
		Source:     d.Source,
		EventID:    d.EventID,
		CreatedAt:  d.CreatedAt,
		UpdatedAt:  d.UpdatedAt,
	}
	// The columns are NOT NULL unix timestamps; a zero time would land as
	// a pre-epoch negative. Both stamps are set on every real record —
	// the guards are defense in depth.
	if out.CreatedAt.IsZero() {
		out.CreatedAt = time.Now()
	}
	if out.UpdatedAt.IsZero() {
		out.UpdatedAt = out.CreatedAt
	}
	return out
}

// saveAppDelivery is the upsert both dialects share: sqlite and postgres
// accept the same ON CONFLICT DO UPDATE shape, so it runs through the
// placeholder-rewriting execTx unchanged.
const saveAppDelivery = `INSERT INTO app_deliveries
	(id, app_id, provider, status, level, retry_count, last_error,
	 audience_id, category, source, event_id, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(id) DO UPDATE SET
		app_id = excluded.app_id,
		provider = excluded.provider,
		status = excluded.status,
		level = excluded.level,
		retry_count = excluded.retry_count,
		last_error = excluded.last_error,
		audience_id = excluded.audience_id,
		category = excluded.category,
		source = excluded.source,
		event_id = excluded.event_id,
		updated_at = excluded.updated_at`

// SaveAppDeliveries upserts a batch of terminal snapshots in one
// transaction — the async writer's flush unit. A task keeps exactly one
// row: later snapshots of the same id overwrite in place.
func (db *DB) SaveAppDeliveries(batch []*AppDelivery) error {
	if len(batch) == 0 {
		return nil
	}
	tx, err := db.sql.Begin()
	if err != nil {
		return fmt.Errorf("store: app deliveries: begin: %w", err)
	}
	for _, d := range batch {
		if _, err := db.execTx(tx, saveAppDelivery,
			d.ID, d.AppID, d.Provider, d.Status, d.Level, d.RetryCount,
			d.LastError, d.AudienceID, d.Category, d.Source, d.EventID,
			d.CreatedAt.Unix(), d.UpdatedAt.Unix(),
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: app deliveries: upsert %s: %w", d.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: app deliveries: commit: %w", err)
	}
	return nil
}

// AppDeliveryByID reads one persisted snapshot back — the verification
// face for the async writer (and the seed of the §3.3 query faces).
func (db *DB) AppDeliveryByID(id string) (*AppDelivery, error) {
	row := db.queryRow(
		appDeliveryColumns+` WHERE id = ?`, id,
	)
	return scanAppDelivery(row)
}

// AppDeliveryFilter carries the §13.4 query dimensions the merged read
// (APP-M3-03) applies to the persisted half. Field semantics mirror the
// memory hot window's deliverystore.Filter exactly — Since/Until bound
// created_at, so the union of both halves filters on the same stamp.
type AppDeliveryFilter struct {
	Status     string
	Provider   string
	Level      string
	AudienceID string
	Category   string
	Source     string
	Since      time.Time
	Until      time.Time
}

// appDeliveryMergeCap bounds one merged read's database half. The hot
// window is bounded by its own ring; without a cap the persisted half
// (7-day retention) could outgrow the merge on a loud app. A read past
// the cap truncates the oldest rows — the history stays queryable, the
// newest rows always win the sort.
const appDeliveryMergeCap = 10000

// ListAppDeliveries reads the persisted half of the merged query face:
// every snapshot matching the filter, newest first with the task ID as
// the deterministic tiebreak (the same order the api-side merge applies
// across both halves). A nil filter lists everything.
func (db *DB) ListAppDeliveries(f *AppDeliveryFilter) ([]*AppDelivery, error) {
	q := appDeliveryColumns
	var args []any
	if f != nil {
		var where []string
		add := func(cond, val string) {
			where = append(where, cond)
			args = append(args, val)
		}
		if f.Status != "" {
			add("status = ?", f.Status)
		}
		if f.Provider != "" {
			add("provider = ?", f.Provider)
		}
		if f.Level != "" {
			add("level = ?", f.Level)
		}
		if f.AudienceID != "" {
			add("audience_id = ?", f.AudienceID)
		}
		if f.Category != "" {
			add("category = ?", f.Category)
		}
		if f.Source != "" {
			add("source = ?", f.Source)
		}
		if !f.Since.IsZero() {
			where = append(where, "created_at >= ?")
			args = append(args, f.Since.Unix())
		}
		if !f.Until.IsZero() {
			where = append(where, "created_at <= ?")
			args = append(args, f.Until.Unix())
		}
		if len(where) > 0 {
			q += " WHERE " + strings.Join(where, " AND ")
		}
	}
	args = append(args, appDeliveryMergeCap)
	rows, err := db.query(q+` ORDER BY updated_at DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: app deliveries list: %w", err)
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

// ListDeliveriesForAudiences is the recipient notification list's
// persisted half (APP-M7-03, contract §1): every snapshot whose
// audience_id names one of the caller's visible audiences — the set is
// computed per request by the api layer from the live registry, the
// store just filters. Newest first with the id tiebreak, capped at the
// same merge bound as ListAppDeliveries. An empty (or nil) set answers
// an empty list — a user in no audience sees nothing.
func (db *DB) ListDeliveriesForAudiences(audienceIDs []string) ([]*AppDelivery, error) {
	if len(audienceIDs) == 0 {
		return []*AppDelivery{}, nil
	}
	args := make([]any, 0, len(audienceIDs)+1)
	marks := make([]string, 0, len(audienceIDs))
	for _, id := range audienceIDs {
		marks = append(marks, "?")
		args = append(args, id)
	}
	args = append(args, appDeliveryMergeCap)
	rows, err := db.query(appDeliveryColumns+
		` WHERE audience_id IN (`+strings.Join(marks, ", ")+`)`+
		` ORDER BY updated_at DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: recipient deliveries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []*AppDelivery{}
	for rows.Next() {
		d, err := scanAppDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ToStore projects a persisted snapshot back onto the state-machine
// record so the merged read answers one wire shape. The lifecycle fields
// the history does not persist (max attempts, next retry stamp) come
// back zero — they describe the retry loop, not the terminal state.
func (a *AppDelivery) ToStore() *deliverystore.Delivery {
	if a == nil {
		return nil
	}
	created, updated := a.CreatedAt, a.UpdatedAt
	if created.IsZero() && !updated.IsZero() {
		created = updated
	}
	return &deliverystore.Delivery{
		ID:         a.ID,
		Provider:   a.Provider,
		Status:     a.Status,
		Level:      a.Level,
		RetryCount: a.RetryCount,
		LastError:  a.LastError,
		AudienceID: a.AudienceID,
		Category:   a.Category,
		Source:     a.Source,
		EventID:    a.EventID,
		CreatedAt:  created,
		UpdatedAt:  updated,
	}
}
