package store

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func newEventsDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// APP-M3-05: the event row lands at acceptance and reads back whole.
func TestSaveAppEventRoundTrip(t *testing.T) {
	db := newEventsDB(t)
	stamp := time.Unix(1764900000, 0).UTC()
	ev := &AppEvent{ID: "evt-1", AppID: "demo", Kind: "node_down",
		Target: "user.alice", Urgency: "urgent", Title: "node 17 down", CreatedAt: stamp}
	if err := db.SaveAppEvent(ev); err != nil {
		t.Fatalf("save: %v", err)
	}

	got, err := db.AppEventByID("evt-1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.ID != "evt-1" || got.AppID != "demo" || got.Kind != "node_down" ||
		got.Target != "user.alice" || got.Urgency != "urgent" ||
		got.Title != "node 17 down" || !got.CreatedAt.Equal(stamp) {
		t.Fatalf("round trip: %+v", got)
	}

	if _, err := db.AppEventByID("evt-missing"); err != ErrNotFound {
		t.Fatalf("unknown event: err=%v, want ErrNotFound", err)
	}
}

// An integrator re-pushing the same outbox id must not clobber the
// first acceptance — the dedup gate folds the repeat, and the row keeps
// the original stamp.
func TestSaveAppEventKeepsFirstAcceptance(t *testing.T) {
	db := newEventsDB(t)
	first := time.Unix(1764900000, 0).UTC()
	if err := db.SaveAppEvent(&AppEvent{ID: "evt-9", AppID: "demo",
		Kind: "deploy", CreatedAt: first}); err != nil {
		t.Fatalf("first save: %v", err)
	}
	later := first.Add(2 * time.Hour)
	if err := db.SaveAppEvent(&AppEvent{ID: "evt-9", AppID: "demo",
		Kind: "deploy", Title: "repeat push", CreatedAt: later}); err != nil {
		t.Fatalf("repeat save: %v", err)
	}

	got, err := db.AppEventByID("evt-9")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !got.CreatedAt.Equal(first) || got.Title != "" {
		t.Fatalf("repeat push clobbered the first acceptance: %+v", got)
	}
}

// A trigger accepted without a wall stamp takes the write-time stamp.
func TestSaveAppEventDefaultsStamp(t *testing.T) {
	db := newEventsDB(t)
	if err := db.SaveAppEvent(&AppEvent{ID: "evt-now", AppID: "demo", Kind: "deploy"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := db.AppEventByID("evt-now")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.CreatedAt.IsZero() {
		t.Fatal("default stamp missing")
	}
}

func TestAppEventsByAppNewestFirst(t *testing.T) {
	db := newEventsDB(t)
	base := time.Unix(1764900000, 0).UTC()
	for i, id := range []string{"evt-a", "evt-b", "evt-c"} {
		if err := db.SaveAppEvent(&AppEvent{ID: id, AppID: "demo",
			Kind: "deploy", CreatedAt: base.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatalf("save %s: %v", id, err)
		}
	}
	if err := db.SaveAppEvent(&AppEvent{ID: "evt-other", AppID: "other",
		Kind: "deploy", CreatedAt: base}); err != nil {
		t.Fatalf("save other: %v", err)
	}

	got, err := db.AppEventsByApp("demo", 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 3 || got[0].ID != "evt-c" || got[1].ID != "evt-b" || got[2].ID != "evt-a" {
		t.Fatalf("order: want newest first [c b a], got %+v", ids(got))
	}

	got, err = db.AppEventsByApp("demo", 2)
	if err != nil {
		t.Fatalf("limited list: %v", err)
	}
	if len(got) != 2 || got[0].ID != "evt-c" || got[1].ID != "evt-b" {
		t.Fatalf("limit: want the two newest, got %+v", ids(got))
	}
}

func ids(evs []*AppEvent) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.ID
	}
	return out
}

// Fanout linkage: one event folds into several delivery tasks, every row
// carries the event id, and the read face answers exactly that event's
// rows for that app — a same-id event on another app and a sibling event
// on the same app stay out.
func TestAppDeliveriesByEventLinksFanout(t *testing.T) {
	db := newEventsDB(t)
	if err := db.SaveAppEvent(&AppEvent{ID: "evt-1", AppID: "demo",
		Kind: "deploy", CreatedAt: time.Unix(1764900000, 0)}); err != nil {
		t.Fatalf("save event: %v", err)
	}

	base := time.Unix(1764900001, 0)
	var batch []*AppDelivery
	for i, aud := range []string{"user.alice", "user.bob", "group:oncall"} {
		batch = append(batch, &AppDelivery{ID: fmt.Sprintf("d-%d", i), AppID: "demo",
			Provider: "webhook", Status: "delivered", AudienceID: aud, Category: "deploy",
			Source: "app:demo", EventID: "evt-1",
			CreatedAt: base.Add(time.Duration(i) * time.Second), UpdatedAt: base})
	}
	// Noise that must stay out: the same event id from another app, and
	// a sibling event on this app.
	batch = append(batch,
		&AppDelivery{ID: "d-x", AppID: "other", Provider: "webhook", Status: "delivered",
			EventID: "evt-1", CreatedAt: base, UpdatedAt: base},
		&AppDelivery{ID: "d-y", AppID: "demo", Provider: "webhook", Status: "failed",
			EventID: "evt-2", CreatedAt: base, UpdatedAt: base})
	if err := db.SaveAppDeliveries(batch); err != nil {
		t.Fatalf("seed deliveries: %v", err)
	}

	got, err := db.AppDeliveriesByEvent("demo", "evt-1", 0)
	if err != nil {
		t.Fatalf("by event: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("fanout: want 3 linked deliveries, got %d", len(got))
	}
	for i, d := range got {
		if d.EventID != "evt-1" || d.AppID != "demo" || d.ID != fmt.Sprintf("d-%d", i) {
			t.Fatalf("fanout row %d: %+v", i, d)
		}
	}

	// An intercepted event: the row exists, the dedup gate stopped the
	// dispatch before any task — the answer is no rows.
	if err := db.SaveAppEvent(&AppEvent{ID: "evt-sup", AppID: "demo",
		Kind: "deploy", CreatedAt: base}); err != nil {
		t.Fatalf("save intercepted event: %v", err)
	}
	got, err = db.AppDeliveriesByEvent("demo", "evt-sup", 0)
	if err != nil {
		t.Fatalf("intercepted event: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("intercepted event must have no delivery rows, got %d", len(got))
	}
}

// The store fault arms: every face refuses with the storage error, and
// the by-id read answers ErrNotFound on the empty result.
func TestAppEventFacesSurfaceStoreFaults(t *testing.T) {
	boom := errors.New("storage offline")

	db, _ := scriptDB(t, DialectSQLite, stepFail(boom))
	if err := db.SaveAppEvent(&AppEvent{ID: "e", AppID: "a", Kind: "k"}); !errors.Is(err, boom) {
		t.Fatalf("save fault: %v", err)
	}

	db, _ = scriptDB(t, DialectSQLite, stepRows())
	if _, err := db.AppEventByID("e"); err != ErrNotFound {
		t.Fatalf("empty read: err=%v, want ErrNotFound", err)
	}

	db, _ = scriptDB(t, DialectSQLite, stepFail(boom))
	if _, err := db.AppEventByID("e"); !errors.Is(err, boom) {
		t.Fatalf("read fault: %v", err)
	}

	db, _ = scriptDB(t, DialectSQLite, stepFail(boom))
	if _, err := db.AppEventsByApp("demo", 0); !errors.Is(err, boom) {
		t.Fatalf("list fault: %v", err)
	}

	db, _ = scriptDB(t, DialectSQLite, stepFail(boom))
	if _, err := db.AppDeliveriesByEvent("demo", "evt-1", 0); !errors.Is(err, boom) {
		t.Fatalf("by-event fault: %v", err)
	}
}

// APP-M3-03: the persisted half of the merged query face — every §13.4
// dimension filters, the order is updated_at DESC with the task ID as
// the deterministic tiebreak, and the created_at window bounds the same
// stamp the memory hot window filters on.
func TestListAppDeliveriesFiltersAndOrder(t *testing.T) {
	db := newEventsDB(t)
	base := time.Unix(1764900000, 0)
	mk := func(id, app, status, aud, cat, prov string, age time.Duration, updated time.Duration) *AppDelivery {
		return &AppDelivery{ID: id, AppID: app, Provider: prov, Status: status,
			Level: "error", AudienceID: aud, Category: cat, Source: "app:" + app,
			EventID:   "evt-" + id,
			CreatedAt: base.Add(age), UpdatedAt: base.Add(age + updated)}
	}
	seed := []*AppDelivery{
		mk("d-old", "demo", "failed", "user.alice", "deploy", "webhook", 3*time.Hour, 0),
		mk("d-mid", "demo", "delivered", "user.alice", "deploy", "webhook", 2*time.Hour, 0),
		mk("d-new", "demo", "delivered", "user.bob", "deploy", "email", 1*time.Hour, 0),
		mk("d-other", "other", "delivered", "user.alice", "deploy", "webhook", 1*time.Hour, 0),
		mk("d-dead", "demo", "dead", "user.alice", "billing", "sms", 30*time.Minute, 0),
	}
	// d-old carries the oldest updated_at but the tiebreak must be
	// proven: give two rows the same updated_at stamp.
	seed[0].UpdatedAt = seed[1].UpdatedAt
	if err := db.SaveAppDeliveries(seed); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Unfiltered: newest first; the tied pair splits by id DESC
	// ("d-old" > "d-mid" lexicographically).
	got, err := db.ListAppDeliveries(nil)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var ids []string
	for _, d := range got {
		ids = append(ids, d.ID)
	}
	if len(ids) != 5 || ids[0] != "d-old" || ids[1] != "d-mid" || ids[2] != "d-other" ||
		ids[3] != "d-new" || ids[4] != "d-dead" {
		t.Fatalf("order: want [d-old d-mid d-other d-new d-dead], got %v", ids)
	}

	if got, err = db.ListAppDeliveries(&AppDeliveryFilter{Status: "delivered"}); err != nil {
		t.Fatalf("status list: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("status=delivered: want 3, got %v", ids)
	}
	if got, err = db.ListAppDeliveries(&AppDeliveryFilter{Source: "app:demo", Category: "deploy", AudienceID: "user.alice"}); err != nil {
		t.Fatalf("dims list: %v", err)
	}
	if len(got) != 2 || got[0].ID != "d-old" || got[1].ID != "d-mid" {
		t.Fatalf("demo/deploy/alice: want [d-old d-mid], got %v", ids)
	}
	if got, err = db.ListAppDeliveries(&AppDeliveryFilter{Provider: "email"}); err != nil {
		t.Fatalf("provider list: %v", err)
	}
	if len(got) != 1 || got[0].ID != "d-new" {
		t.Fatalf("provider=email: want [d-new], got %v", ids)
	}
	seed[4].Level = "warn"
	if err := db.SaveAppDeliveries(seed[4:]); err != nil {
		t.Fatalf("relevel: %v", err)
	}
	if got, err = db.ListAppDeliveries(&AppDeliveryFilter{Level: "warn"}); err != nil {
		t.Fatalf("level list: %v", err)
	}
	if len(got) != 1 || got[0].ID != "d-dead" {
		t.Fatalf("level=warn: want [d-dead], got %v", ids)
	}

	got, err = db.ListAppDeliveries(&AppDeliveryFilter{
		Since: base.Add(-1 * time.Hour), Until: base.Add(2 * time.Hour)})
	if err != nil {
		t.Fatalf("window list: %v", err)
	}
	// created_at in [-1h, +2h] inclusive: d-mid (+2h, on the boundary),
	// d-new (+1h), d-other (+1h), d-dead (+30m) — d-old (+3h) is out.
	if len(got) != 4 || got[0].ID != "d-mid" || got[1].ID != "d-other" ||
		got[2].ID != "d-new" || got[3].ID != "d-dead" {
		t.Fatalf("window: want [d-mid d-other d-new d-dead], got %v", ids)
	}

	// The projection restores the state-machine shape the wire contract
	// carries.
	row := got[0].ToStore()
	if row.Source != "app:demo" && row.Source != "app:other" {
		t.Fatalf("projection lost the source: %+v", row)
	}
	if row.EventID != "evt-"+row.ID || row.CreatedAt.IsZero() || row.UpdatedAt.IsZero() {
		t.Fatalf("projection fields: %+v", row)
	}
	// A snapshot carrying only the terminal stamp (the defensive shape
	// the upsert never writes) projects created = updated.
	orphan := (&AppDelivery{ID: "d-orphan", UpdatedAt: base}).ToStore()
	if !orphan.CreatedAt.Equal(base) || !orphan.UpdatedAt.Equal(base) {
		t.Fatalf("created fallback: %+v", orphan)
	}
	if (*AppDelivery)(nil).ToStore() != nil {
		t.Fatal("nil projection must stay nil")
	}
}

// The merged-read fault arms: a storage failure and the row-shape faults
// surface on the list face.
func TestListAppDeliveriesFaultArms(t *testing.T) {
	boom := errors.New("storage offline")
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom))
	if _, err := db.ListAppDeliveries(&AppDeliveryFilter{Status: "delivered"}); !errors.Is(err, boom) {
		t.Fatalf("list fault: %v", err)
	}

	badStamp := make([]driver.Value, 13)
	badStamp[11] = "not-a-timestamp"
	db, _ = scriptDB(t, DialectSQLite, stepRows(badStamp))
	if _, err := db.ListAppDeliveries(nil); err == nil {
		t.Fatal("undecodable stamp must surface")
	}

	db, _ = scriptDB(t, DialectSQLite,
		stepRowsNextErr(badStamp, errors.New("iterating offline")))
	if _, err := db.ListAppDeliveries(nil); err == nil {
		t.Fatal("iteration fault must surface")
	}
}

// The row-shape arms: a stamp the scanner cannot decode, and an
// iteration error after the first row, surface on both read faces.
func TestAppEventReadsSurfaceScanFaults(t *testing.T) {
	badStamp := []driver.Value{"evt-1", "demo", "deploy", nil, nil, nil, "not-a-timestamp"}

	db, _ := scriptDB(t, DialectSQLite, stepRows(badStamp))
	if _, err := db.AppEventsByApp("demo", 0); err == nil {
		t.Fatal("undecodable event stamp must surface")
	}

	db, _ = scriptDB(t, DialectSQLite,
		stepRowsNextErr(badStamp, errors.New("iterating offline")))
	if _, err := db.AppEventsByApp("demo", 0); err == nil {
		t.Fatal("iteration fault must surface")
	}

	badDelivery := make([]driver.Value, 13)
	badDelivery[11] = "not-a-timestamp"
	db, _ = scriptDB(t, DialectSQLite, stepRows(badDelivery))
	if _, err := db.AppDeliveriesByEvent("demo", "evt-1", 0); err == nil {
		t.Fatal("undecodable delivery stamp must surface")
	}

	db, _ = scriptDB(t, DialectSQLite,
		stepRowsNextErr(badDelivery, errors.New("iterating offline")))
	if _, err := db.AppDeliveriesByEvent("demo", "evt-1", 0); err == nil {
		t.Fatal("iteration fault must surface")
	}
}
