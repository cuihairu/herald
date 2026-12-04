package store

import (
	"database/sql"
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
		`SELECT id, app_id, provider, status, level, retry_count, last_error,
			audience_id, category, source, event_id, created_at, updated_at
		 FROM app_deliveries WHERE id = ?`, id,
	)
	var (
		d                                AppDelivery
		provider, status, level, lastErr sql.NullString
		audience, category, source, evID sql.NullString
		createdAt, updatedAt             int64
	)
	if err := row.Scan(&d.ID, &d.AppID, &provider, &status, &level, &d.RetryCount,
		&lastErr, &audience, &category, &source, &evID, &createdAt, &updatedAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: app delivery %s: %w", id, err)
	}
	d.Provider, d.Status, d.Level, d.LastError = provider.String, status.String, level.String, lastErr.String
	d.AudienceID, d.Category, d.Source, d.EventID = audience.String, category.String, source.String, evID.String
	d.CreatedAt = time.Unix(createdAt, 0).UTC()
	d.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return &d, nil
}
