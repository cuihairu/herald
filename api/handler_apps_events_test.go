package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/core/deliverystore"
	"github.com/cuihairu/herald/internal/appplatform"
	"github.com/cuihairu/herald/internal/store"
)

// eventsEnv is the dispatch env with a §3-shaped namespace: the notice
// category registered, audience user.1 holding an email surface and a
// subscription — the ids the target mapping produces.
func eventsEnv(t *testing.T) *testEnv {
	t.Helper()
	reg := seedAppsRegistry()
	if err := reg.RegisterCategory("demo-app", "notice", "normal"); err != nil {
		t.Fatalf("register category: %v", err)
	}
	relations := audience.NewRegistry()
	surfaces := audience.NewSurfaceRegistry()
	if _, err := surfaces.Activate("user.1", "email", "user1@example.com", "test"); err != nil {
		t.Fatalf("activate user.1: %v", err)
	}
	if err := relations.Subscribe(audience.Relation{
		AudienceID: "user.1", Category: "notice", Channel: "email",
		Type: audience.RelationSubscription, Source: "test",
	}); err != nil {
		t.Fatalf("subscribe user.1: %v", err)
	}
	policy, err := audience.NewDeliveryPolicy(map[string]string{"notice": "normal"}, nil, nil, false)
	if err != nil {
		t.Fatalf("policy: %v", err)
	}
	e := newTestEnv(t, func(c *Config) {
		c.Apps = reg
		c.Delivery = policy
		c.Filter = audience.NewFilter(relations, surfaces)
		c.FeedRelations = relations
		c.FeedSurfaces = surfaces
	})
	if err := e.runtime.RegisterProvider("email", &stubProvider{name: "email", pType: "email"}, true); err != nil {
		t.Fatalf("register provider: %v", err)
	}
	return e
}

// post is one §3 event submission with the trigger-scope token.
func (e *testEnv) postEvent(t *testing.T, body string) (int, map[string]any) {
	t.Helper()
	return e.do(t, "POST", "/api/v1/apps/demo-app/events", body,
		map[string]string{"Authorization": "Bearer demo-app-full"})
}

// TestAppEventsMapsOntoDispatch walks the §3 mapping: severity→urgency
// table, target→audiences ref mapping, outbox id→event_id threading (the
// field the §13.5 callback echoes back), meta→params.
func TestAppEventsMapsOntoDispatch(t *testing.T) {
	e := eventsEnv(t)

	cases := []struct {
		severity string
		urgency  string
	}{
		{"critical", "critical"},
		{"warning", "urgent"},
		{"info", "normal"},
	}
	for _, tc := range cases {
		code, resp := e.postEvent(t, `{"id":77,"kind":"notice","severity":"`+tc.severity+
			`","title":"n","target":"user:1","dedup_key":"k-`+tc.severity+
			`","meta":{"node":"n1"}}`)
		if code != http.StatusOK {
			t.Fatalf("severity %s: code = %d, resp = %v", tc.severity, code, resp)
		}
		out := resp["data"].(map[string]any)
		if out["urgency"] != tc.urgency {
			t.Fatalf("severity %s: urgency = %v, want %s", tc.severity, out["urgency"], tc.urgency)
		}
	}

	// Non-ref targets pass through verbatim — "admin" is already a
	// well-formed registry id. No relation exists for it, so the
	// acceptance succeeds with an empty plan (refused, no tasks).
	code, resp := e.postEvent(t, `{"id":78,"kind":"notice","severity":"warning","title":"n","target":"admin"}`)
	if code != http.StatusOK {
		t.Fatalf("admin target: code = %d, resp = %v", code, resp)
	}
	out := resp["data"].(map[string]any)
	if tasks, ok := out["task_ids"].([]any); ok && len(tasks) != 0 {
		t.Fatalf("admin target should match nobody, got tasks %v", tasks)
	}
}

// TestAppEventsTaskCarriesEventID drains the queue after a §3 accept and
// asserts the outbox id rode through to the delivery task — the planner
// half of the receipt-correlation loop.
func TestAppEventsTaskCarriesEventID(t *testing.T) {
	e := eventsEnv(t)
	code, resp := e.postEvent(t, `{"id":42,"kind":"notice","severity":"info","title":"公告","body":"正文","target":"user:1"}`)
	if code != http.StatusOK {
		t.Fatalf("code = %d, resp = %v", code, resp)
	}
	out := resp["data"].(map[string]any)
	if out["suppressed"] == true {
		t.Fatalf("first sighting suppressed: %v", out)
	}
	ids := out["task_ids"].([]any)
	if len(ids) != 1 {
		t.Fatalf("task_ids = %v, want one task", ids)
	}
	task, err := e.queue.Pop(context.Background())
	if err != nil || task == nil {
		t.Fatalf("pop: %v / %v", task, err)
	}
	if task.AudienceID != "user.1" || task.Category != "notice" {
		t.Fatalf("task dims: %+v", task)
	}
	if task.EventID != "42" {
		t.Fatalf("task event_id = %q, want \"42\"", task.EventID)
	}
}

// TestAppEventsRefusals walks the adapter's own contract: bad severity,
// missing kind/target, non-object meta, unregistered kind, wrong scope.
func TestAppEventsRefusals(t *testing.T) {
	e := eventsEnv(t)
	cases := []struct {
		name string
		body string
		code int
	}{
		{"bad severity", `{"id":1,"kind":"notice","severity":"alarm","title":"x","target":"user:1"}`, 422},
		{"empty severity", `{"id":1,"kind":"notice","title":"x","target":"user:1"}`, 422},
		{"missing kind", `{"id":1,"severity":"info","title":"x","target":"user:1"}`, 422},
		{"missing target", `{"id":1,"kind":"notice","severity":"info","title":"x"}`, 422},
		{"meta not an object", `{"id":1,"kind":"notice","severity":"info","title":"x","target":"user:1","meta":[1,2]}`, 400},
		{"unregistered kind", `{"id":1,"kind":"bill","severity":"info","title":"x","target":"user:1"}`, 422},
		{"broken JSON", `{"id":1,"kind":`, 400},
	}
	for _, tc := range cases {
		code, _ := e.postEvent(t, tc.body)
		if code != tc.code {
			t.Fatalf("%s: code = %d, want %d", tc.name, code, tc.code)
		}
	}

	// The trigger scope gates the face like dispatch: a query-scope
	// token is one uniform 403.
	code, _ := e.do(t, "POST", "/api/v1/apps/demo-app/events",
		`{"id":1,"kind":"notice","severity":"info","title":"x","target":"user:1"}`,
		map[string]string{"Authorization": "Bearer demo-app-config"})
	if code != http.StatusForbidden {
		t.Fatalf("config token: code = %d, want 403", code)
	}
}

// TestAppEventsRoundTripDedup: a repeat §3 event with the same dedup_key
// folds like any dispatch — the acceptance answers suppressed.
func TestAppEventsRoundTripDedup(t *testing.T) {
	e := eventsEnv(t)
	body := `{"id":9,"kind":"notice","severity":"info","title":"公告","target":"user:1","dedup_key":"ann-1"}`
	if code, _ := e.postEvent(t, body); code != http.StatusOK {
		t.Fatalf("first: code = %d", code)
	}
	code, resp := e.postEvent(t, body)
	if code != http.StatusOK {
		t.Fatalf("repeat: code = %d", code)
	}
	out := resp["data"].(map[string]any)
	if out["suppressed"] != true {
		t.Fatalf("repeat not suppressed: %v", out)
	}
	// Sanity: the payload really is the §3 shape end to end.
	raw, _ := json.Marshal(out)
	if len(raw) == 0 {
		t.Fatalf("empty outcome")
	}
}

// APP-M3-05: the dispatch face persists one event row per accepted
// trigger, before the dedup gate runs. An integrator-supplied id rides
// through; a trigger without one mints its own. A suppressed repeat
// still gets its event row and no delivery rows — "event present,
// deliveries absent" is the interception semantics.
func TestAppDispatchPersistsEvents(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	e := dispatchEnv(t, func(c *Config) { c.AppHistory = db })
	trigger := map[string]string{"Authorization": "Bearer demo-app-trigger"}
	reg := map[string]string{"Authorization": "Bearer demo-app-full"}
	if code, _ := e.do(t, "POST", "/api/v1/apps/demo-app/categories", `{"name":"alerts","default_urgency":"urgent"}`, reg); code != 200 {
		t.Fatalf("category register: got %d", code)
	}

	// An explicit event id rides through to the event row with the
	// request's taxonomy.
	code, body := e.do(t, "POST", "/api/v1/apps/demo-app/dispatch",
		`{"category":"alerts","audiences":["alice"],"event_id":"evt-ext-1","title":"node down"}`, trigger)
	if code != 200 {
		t.Fatalf("dispatch: got %d %v", code, body)
	}
	ev, err := db.AppEventByID("evt-ext-1")
	if err != nil {
		t.Fatalf("event row: %v", err)
	}
	if ev.AppID != "demo-app" || ev.Kind != "alerts" || ev.Urgency != "urgent" ||
		ev.Target != "alice" || ev.Title != "node down" {
		t.Fatalf("event row content: %+v", ev)
	}

	// No id supplied: the face mints one, so the row exists and is
	// distinct from any prior event.
	code, _ = e.do(t, "POST", "/api/v1/apps/demo-app/dispatch",
		`{"category":"alerts","audiences":["alice"],"title":"second trigger"}`, trigger)
	if code != 200 {
		t.Fatalf("second dispatch: got %d", code)
	}
	events, err := db.AppEventsByApp("demo-app", 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("event rows: want 2, got %d (%v)", len(events), events)
	}
	var minted string
	for _, ev := range events {
		if ev.ID != "evt-ext-1" {
			minted = ev.ID
		}
	}
	if minted == "" {
		t.Fatalf("no minted id among %v", events)
	}

	// The same trigger again: the dedup gate folds the dispatch, but the
	// event row still lands — with no delivery rows behind it.
	code, body = e.do(t, "POST", "/api/v1/apps/demo-app/dispatch",
		`{"category":"alerts","audiences":["alice"],"title":"second trigger"}`, trigger)
	if code != 200 {
		t.Fatalf("repeat dispatch: got %d", code)
	}
	if body["data"].(map[string]any)["suppressed"] != true {
		t.Fatalf("repeat: want suppressed, got %v", body)
	}
	events, err = db.AppEventsByApp("demo-app", 0)
	if err != nil {
		t.Fatalf("list events after repeat: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("intercepted event must still land: want 3 rows, got %d", len(events))
	}
	var intercepted string
	for _, ev := range events {
		if ev.Title == "second trigger" && ev.ID != minted {
			intercepted = ev.ID
		}
	}
	if intercepted == "" {
		t.Fatalf("the folded repeat has no event row: %v", events)
	}
	linked, err := db.AppDeliveriesByEvent("demo-app", intercepted, 0)
	if err != nil {
		t.Fatalf("linked deliveries: %v", err)
	}
	if len(linked) != 0 {
		t.Fatalf("intercepted event has delivery rows: %+v", linked)
	}

	// A dead store must not fail the trigger — the write is best effort.
	closed, err := store.Open(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatalf("open closed store: %v", err)
	}
	_ = closed.Close()
	e = dispatchEnv(t, func(c *Config) { c.AppHistory = closed })
	if code, _ := e.do(t, "POST", "/api/v1/apps/demo-app/categories", `{"name":"alerts","default_urgency":"urgent"}`, reg); code != 200 {
		t.Fatalf("category register on the dead-store env: got %d", code)
	}
	if code, _ := e.do(t, "POST", "/api/v1/apps/demo-app/dispatch",
		`{"category":"alerts","audiences":["alice"]}`, trigger); code != 200 {
		t.Fatalf("dispatch with dead history store: got %d, want 200", code)
	}
}

// Nil store keeps the dispatch face working with no event history (the
// pre-M3-05 shape stays legal).
func TestAppDispatchNilEventStore(t *testing.T) {
	e := dispatchEnv(t)
	reg := map[string]string{"Authorization": "Bearer demo-app-full"}
	if code, _ := e.do(t, "POST", "/api/v1/apps/demo-app/categories", `{"name":"alerts","default_urgency":"urgent"}`, reg); code != 200 {
		t.Fatalf("category register: got %d", code)
	}
	if code, _ := e.do(t, "POST", "/api/v1/apps/demo-app/dispatch",
		`{"category":"alerts","audiences":["alice"]}`, map[string]string{"Authorization": "Bearer demo-app-trigger"}); code != 200 {
		t.Fatal("dispatch without event history must still deliver")
	}
}

// APP-M3-03: the §13.4 delivery query answers the union of the memory
// hot window and the persisted history — deduped by task ID with the
// newer stamp winning, one stable order across both halves, the wire
// contract (total/offset/limit/deliveries with the delivery-store row
// shape) unchanged.
func TestAppDeliveriesMergedFace(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	e := dispatchEnv(t, func(c *Config) { c.AppHistory = db })
	trigger := map[string]string{"Authorization": "Bearer demo-app-trigger"}
	full := map[string]string{"Authorization": "Bearer demo-app-full"}
	if code, _ := e.do(t, "POST", "/api/v1/apps/demo-app/categories", `{"name":"alerts","default_urgency":"urgent"}`, full); code != 200 {
		t.Fatalf("category register: got %d", code)
	}

	// One live task: dispatch and walk it through the real deliver path
	// so the memory hot window holds its terminal row.
	code, body := e.do(t, "POST", "/api/v1/apps/demo-app/dispatch",
		`{"category":"alerts","audiences":["alice"],"dedup_key":"k1","event_id":"evt-live"}`, trigger)
	if code != 200 {
		t.Fatalf("dispatch: got %d %v", code, body)
	}
	liveID := ""
	for _, id := range body["data"].(map[string]any)["task_ids"].([]any) {
		liveID, _ = id.(string)
	}
	if liveID == "" {
		t.Fatalf("no task id in %v", body)
	}
	for e.queue.Size() > 0 {
		task, err := e.queue.Pop(context.Background())
		if err != nil || task == nil {
			break
		}
		if err := e.runtime.Deliver(context.Background(), task); err != nil {
			t.Fatalf("deliver queued task: %v", err)
		}
		_ = e.queue.Ack(context.Background(), task.ID)
	}

	// The history half: an older snapshot of the same task (the shape a
	// restart leaves behind) plus two rows the hot window never held.
	base := time.Now().Add(-6 * time.Hour)
	older := &store.AppDelivery{ID: liveID, AppID: "demo-app", Provider: "email",
		Status: "delivered", AudienceID: "alice", Category: "alerts",
		Source: "app:demo-app", EventID: "evt-live",
		CreatedAt: base, UpdatedAt: base}
	hist := []*store.AppDelivery{
		older,
		{ID: "d-hist-1", AppID: "demo-app", Provider: "email", Status: "failed",
			AudienceID: "alice", Category: "alerts", Source: "app:demo-app",
			EventID: "evt-hist-1", CreatedAt: base, UpdatedAt: base},
		{ID: "d-hist-2", AppID: "demo-app", Provider: "email", Status: "dead",
			AudienceID: "bob", Category: "alerts", Source: "app:demo-app",
			EventID: "evt-hist-2", CreatedAt: base.Add(-time.Hour), UpdatedAt: base.Add(-time.Hour)},
	}
	if err := db.SaveAppDeliveries(hist); err != nil {
		t.Fatalf("seed history: %v", err)
	}

	// The merged union: 3 rows, the shared ID counted once.
	code, body = e.do(t, "GET", "/api/v1/apps/demo-app/deliveries", "", full)
	if code != 200 {
		t.Fatalf("deliveries: got %d", code)
	}
	data := body["data"].(map[string]any)
	if data["total"].(float64) != 3 {
		t.Fatalf("total: want 3 (memory row + 2 history rows), got %v", data["total"])
	}
	rows, _ := data["deliveries"].([]any)
	if len(rows) != 3 {
		t.Fatalf("page: want 3 rows, got %d", len(rows))
	}
	// Newest first: the live row (delivered now) leads, the shared ID's
	// stale history stamp must not resurface as a duplicate.
	first := rows[0].(map[string]any)
	if first["id"] != liveID || first["status"] != "delivered" {
		t.Fatalf("shared id: want the newer memory row, got %v", first)
	}
	for _, r := range rows[1:] {
		if r.(map[string]any)["id"] == liveID {
			t.Fatalf("shared id duplicated: %v", rows)
		}
	}
	// A history-only row answers the full delivery-store wire shape.
	histRow := rows[1].(map[string]any)
	if histRow["event_id"] != "evt-hist-1" || histRow["status"] != "failed" ||
		histRow["audience_id"] != "alice" || histRow["source"] != "app:demo-app" {
		t.Fatalf("history row shape: %v", histRow)
	}

	// Cross-page: the same union walks by offset without gaps or dupes.
	code, body = e.do(t, "GET", "/api/v1/apps/demo-app/deliveries?limit=2&offset=2", "", full)
	if code != 200 {
		t.Fatalf("page 2: got %d", code)
	}
	data = body["data"].(map[string]any)
	if data["total"].(float64) != 3 {
		t.Fatalf("page 2 total: want 3, got %v", data["total"])
	}
	rows, _ = data["deliveries"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["id"] != "d-hist-2" {
		t.Fatalf("page 2: want the oldest row alone, got %v", rows)
	}
	code, body = e.do(t, "GET", "/api/v1/apps/demo-app/deliveries?limit=2&offset=9", "", full)
	if code != 200 {
		t.Fatalf("past-end page: got %d", code)
	}
	if rows, _ = body["data"].(map[string]any)["deliveries"].([]any); len(rows) != 0 {
		t.Fatalf("past-end page must answer [], got %v", rows)
	}
	// A negative offset lands on the first page.
	code, body = e.do(t, "GET", "/api/v1/apps/demo-app/deliveries?limit=2&offset=-3", "", full)
	if code != 200 {
		t.Fatalf("negative offset: got %d", code)
	}
	data = body["data"].(map[string]any)
	if data["total"].(float64) != 3 {
		t.Fatalf("negative offset total: want 3, got %v", data["total"])
	}
	rows, _ = data["deliveries"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["id"] != liveID {
		t.Fatalf("negative offset page: want the first two rows, got %v", rows)
	}

	// Filters land on both halves.
	code, body = e.do(t, "GET", "/api/v1/apps/demo-app/deliveries?status=failed", "", full)
	data = body["data"].(map[string]any)
	if data["total"].(float64) != 1 {
		t.Fatalf("status=failed: want the history row, got %v", data["total"])
	}
	code, body = e.do(t, "GET", "/api/v1/apps/demo-app/deliveries?audience=bob", "", full)
	data = body["data"].(map[string]any)
	if data["total"].(float64) != 1 {
		t.Fatalf("audience=bob: want the history row, got %v", data["total"])
	}

	// The history read failing degrades to the hot window instead of
	// taking the face down.
	closed, err := store.Open(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatalf("open closed store: %v", err)
	}
	_ = closed.Close()
	e2 := dispatchEnv(t, func(c *Config) { c.AppHistory = closed })
	if code, _ := e2.do(t, "POST", "/api/v1/apps/demo-app/categories", `{"name":"alerts","default_urgency":"urgent"}`, full); code != 200 {
		t.Fatalf("category register on the closed-store env: got %d", code)
	}
	code, body = e2.do(t, "POST", "/api/v1/apps/demo-app/dispatch",
		`{"category":"alerts","audiences":["alice"],"event_id":"evt-live-2"}`, trigger)
	if code != 200 {
		t.Fatalf("dispatch on the closed-store env: got %d", code)
	}
	for e2.queue.Size() > 0 {
		task, err := e2.queue.Pop(context.Background())
		if err != nil || task == nil {
			break
		}
		if err := e2.runtime.Deliver(context.Background(), task); err != nil {
			t.Fatalf("deliver queued task: %v", err)
		}
		_ = e2.queue.Ack(context.Background(), task.ID)
	}
	code, body = e2.do(t, "GET", "/api/v1/apps/demo-app/deliveries", "", full)
	if code != 200 {
		t.Fatalf("deliveries with a dead history store: got %d", code)
	}
	if data = body["data"].(map[string]any); data["total"].(float64) != 1 {
		t.Fatalf("degraded face: want the hot-window row alone, got %v", data["total"])
	}
}

// The merge's own arms: nil rows on either side drop out, a history
// snapshot newer than the hot window's wins, and equal stamps order by
// task ID descending.
func TestMergeAppDeliveriesArms(t *testing.T) {
	now := time.Now()
	mem := []*deliverystore.Delivery{
		nil, // noise the merge must skip
		{ID: "t-old", Status: "delivering", UpdatedAt: now.Add(-time.Minute)},
		{ID: "t-tie-b", Status: "delivered", UpdatedAt: now},
		{ID: "t-tie-a", Status: "failed", UpdatedAt: now},
	}
	hist := []*store.AppDelivery{
		nil,
		// Newer than the hot window's snapshot of the same task: the
		// persisted state wins.
		{ID: "t-old", Status: "dead", UpdatedAt: now},
		{ID: "t-hist", Status: "delivered", UpdatedAt: now.Add(-time.Hour)},
	}
	out := mergeAppDeliveries(mem, hist)
	if len(out) != 4 {
		t.Fatalf("merge: want 4 rows (nils dropped, shared id folded), got %d: %v", len(out), out)
	}
	// The three now-stamped rows order by id DESC, the hour-old row last.
	want := []string{"t-tie-b", "t-tie-a", "t-old", "t-hist"}
	for i, id := range want {
		if out[i].ID != id {
			t.Fatalf("order[%d]: want %s, got %s (%v)", i, id, out[i].ID, out)
		}
	}
	if out[2].Status != "dead" {
		t.Fatalf("newer history snapshot must win: %+v", out[2])
	}
	if mergeAppDeliveries(nil, nil) == nil || len(mergeAppDeliveries(nil, nil)) != 0 {
		t.Fatal("empty union must stay an empty slice, not nil")
	}
}

// APP-M1-11: the M3-05 event row is the ledger every API replica shares.
// The row below is written the way replica A's accept would leave it
// (cold §11 gate here — the in-process gate has never seen the id), so
// only the store-ledger short-circuit can answer the repeat, and a
// second plan never enqueues on this replica either.
func TestAppDispatchRepeatedEventIDSuppressesAcrossReplicas(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	e := dispatchEnv(t, func(c *Config) { c.AppHistory = db })
	trigger := map[string]string{"Authorization": "Bearer demo-app-trigger"}
	reg := map[string]string{"Authorization": "Bearer demo-app-full"}
	if code, _ := e.do(t, "POST", "/api/v1/apps/demo-app/categories", `{"name":"alerts","default_urgency":"urgent"}`, reg); code != 200 {
		t.Fatalf("category register: got %d", code)
	}

	// Replica A already accepted evt-xrep-1: its event row is in the
	// shared store, this process's gate knows nothing about it.
	if err := db.SaveAppEvent(&store.AppEvent{
		ID: "evt-xrep-1", AppID: "demo-app", Kind: "alerts",
		Target: "alice", Urgency: "urgent", Title: "node down",
	}); err != nil {
		t.Fatalf("seed replica-A event row: %v", err)
	}

	first := `{"category":"alerts","audiences":["alice"],"event_id":"evt-xrep-1","title":"node down"}`
	code, body := e.do(t, "POST", "/api/v1/apps/demo-app/dispatch", first, trigger)
	if code != 200 {
		t.Fatalf("repeat dispatch: got %d %v", code, body)
	}
	data, _ := body["data"].(map[string]any)
	if data == nil || data["suppressed"] != true {
		t.Fatalf("event id accepted at another replica must answer suppressed, got %v", data)
	}
	if _, has := data["task_ids"]; has {
		t.Fatalf("cross-replica repeat enqueued a second plan: %v", data)
	}

	// A fresh id still plans normally — the ledger only bites repeats.
	// The title differs from the folded row so the gate's content leg
	// (§11) stays out of the answer.
	second := `{"category":"alerts","audiences":["alice"],"event_id":"evt-xrep-2","title":"disk full"}`
	code, body = e.do(t, "POST", "/api/v1/apps/demo-app/dispatch", second, trigger)
	if code != 200 {
		t.Fatalf("fresh event id: got %d %v", code, body)
	}
	if data, _ = body["data"].(map[string]any); data == nil || data["suppressed"] == true {
		t.Fatalf("fresh event id must plan, got %v", data)
	}
	if ids, _ := data["task_ids"].([]any); len(ids) == 0 {
		t.Fatalf("fresh event id enqueued nothing: %v", data)
	}
}

// APP-M1-11: a per-request store fold that fails (store down, mirror
// unwired) must not take the face down — the error is logged and the
// request authenticates against the last fold it already holds.
func TestAppScopeSyncFailureFailsOpenOnLastFold(t *testing.T) {
	e := dispatchEnv(t)
	// An unwired mirror: SyncApp refuses every call with a non-NotFound
	// error, the shape a down store produces.
	e.server.appPlatform = appplatform.NewMirror(e.server.apps, nil)
	h := map[string]string{"Authorization": "Bearer demo-app-full"}
	if code, body := e.do(t, "GET", "/api/v1/apps/demo-app", "", h); code != 200 {
		t.Fatalf("store fold failed but the last fold stands: got %d %v", code, body)
	}
}
