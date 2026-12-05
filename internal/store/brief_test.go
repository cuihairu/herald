package store

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cuihairu/herald/core/brief"
)

// briefCst is a hermetic +08:00 zone — the fixed-window scene below is
// pinned to wall clocks in it and must not depend on host tzdata.
var briefCst = time.FixedZone("cst", 8*3600)

func briefAt(day, hour, min int) time.Time {
	return time.Date(2026, time.December, day, hour, min, 0, 0, briefCst)
}

// insertBriefUser rows the app owner the FK wants on postgres.
func insertBriefUser(t *testing.T, db *DB) {
	t.Helper()
	_, err := db.exec(`INSERT INTO users (user_id, username, password_hash, status, created_at)
		VALUES ('usr_owner', 'owner', 'hash', 'active', ?)`, time.Unix(1764900000, 0).Unix())
	if err != nil {
		t.Fatalf("insert brief user: %v", err)
	}
}

// insertBriefApp rows an app directly: the briefing faces read the apps
// table, not the create path, so the seed controls every column. The
// per-app switch goes in as a dialect-appropriate literal — postgres
// BOOLEAN rejects an integer binding.
func insertBriefApp(t *testing.T, db *DB, id, name, status string, on bool) {
	t.Helper()
	flag := "0"
	if on {
		flag = "1"
	}
	if db.dialect == DialectPostgres {
		flag = "FALSE"
		if on {
			flag = "TRUE"
		}
	}
	_, err := db.exec(fmt.Sprintf(`INSERT INTO apps
		(app_id, owner_user_id, display_name, brief_enabled, status, created_at)
		VALUES (?, 'usr_owner', ?, %s, ?, ?)`, flag),
		id, name, status, time.Unix(1764900000, 0).Unix())
	if err != nil {
		t.Fatalf("insert app %s: %v", id, err)
	}
}

func insertBriefDelivery(t *testing.T, db *DB, id, status, prov, lastErr string, at time.Time) {
	t.Helper()
	if err := db.SaveAppDeliveries([]*AppDelivery{{ID: id, AppID: "her_a", Provider: prov,
		Status: status, Level: "error", AudienceID: "ops", Category: "deploy",
		Source: "app:her_a", LastError: lastErr, EventID: briefEventFor(id),
		CreatedAt: at, UpdatedAt: at.Add(time.Hour)}}); err != nil {
		t.Fatalf("insert delivery %s: %v", id, err)
	}
}

// briefEventFor ties one seeded delivery to the intercepted event row.
func briefEventFor(id string) string {
	if id == "bdh" {
		return "evt_hit"
	}
	return ""
}

// seedBriefScene rows the fixed-window scene both dialects share: a
// window 12-05 09:00 ~ 12-06 09:00 (+08) with delivered, failed, dead
// and in-flight rows, one row outside on each side, one intercepted
// event and one event whose dispatch landed.
func seedBriefScene(t *testing.T, db *DB) {
	t.Helper()
	insertBriefUser(t, db)
	insertBriefApp(t, db, "her_a", "订单服务", "enabled", true)
	insertBriefDelivery(t, db, "bd1", "delivered", "webhook", "", briefAt(5, 12, 0))
	insertBriefDelivery(t, db, "bd2", "delivered", "email", "", briefAt(5, 15, 0))
	insertBriefDelivery(t, db, "bd3", "failed", "email", "smtp 550 mailbox unavailable", briefAt(5, 18, 0))
	insertBriefDelivery(t, db, "bd4", "dead", "webhook", "dial tcp: timeout", briefAt(6, 2, 0))
	insertBriefDelivery(t, db, "bd5", "delivering", "webhook", "", briefAt(6, 5, 0))
	insertBriefDelivery(t, db, "bd0", "delivered", "webhook", "", briefAt(4, 8, 0))
	insertBriefDelivery(t, db, "bp1", "delivered", "webhook", "", briefAt(4, 10, 30))
	insertBriefDelivery(t, db, "bp2", "failed", "email", "smtp relay denied", briefAt(4, 11, 0))
	insertBriefDelivery(t, db, "bdh", "delivered", "webhook", "", briefAt(5, 14, 30))
	for _, ev := range []*AppEvent{
		{ID: "evt_sup", AppID: "her_a", Kind: "notify", CreatedAt: briefAt(6, 1, 0)},
		{ID: "evt_hit", AppID: "her_a", Kind: "notify", CreatedAt: briefAt(5, 14, 0)},
		{ID: "evt_out", AppID: "her_a", Kind: "notify", CreatedAt: briefAt(4, 7, 0)},
		{ID: "evt_other", AppID: "sibling", Kind: "notify", CreatedAt: briefAt(6, 1, 0)},
	} {
		if err := db.SaveAppEvent(ev); err != nil {
			t.Fatalf("insert event %s: %v", ev.ID, err)
		}
	}
}

func briefQuery(win brief.Window) *AppDeliveryStatsQuery {
	return &AppDeliveryStatsQuery{AppID: "her_a", Since: win.Since, Until: win.Until}
}

func briefWindow() (brief.Spec, brief.Window, *brief.Window) {
	spec, err := brief.ParseDaily("09:00", briefCst)
	if err != nil {
		panic(err)
	}
	start, end := spec.Window(briefAt(6, 10, 0))
	prev := &brief.Window{Since: start.Add(-24 * time.Hour), Until: start}
	return spec, brief.Window{Since: start, Until: end}, prev
}

// APP-M5-01: BriefApps answers enabled apps with the switch on, in
// stable app_id order.
func TestBriefApps(t *testing.T) {
	db := newEventsDB(t)
	insertBriefUser(t, db)
	insertBriefApp(t, db, "her_b", "备份服务", "enabled", true)
	insertBriefApp(t, db, "her_c", "静音服务", "enabled", false)
	insertBriefApp(t, db, "her_a", "订单服务", "enabled", true)
	insertBriefApp(t, db, "her_d", "停用服务", "disabled", true)

	got, err := db.BriefApps()
	if err != nil {
		t.Fatalf("brief apps: %v", err)
	}
	want := []brief.AppRef{
		{AppID: "her_a", DisplayName: "订单服务", Owner: "owner"},
		{AppID: "her_b", DisplayName: "备份服务", Owner: "owner"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targets: got %+v, want %+v", got, want)
	}

	// An empty table still answers a non-nil slice.
	empty := newEventsDB(t)
	apps, err := empty.BriefApps()
	if err != nil {
		t.Fatalf("empty brief apps: %v", err)
	}
	if apps == nil || len(apps) != 0 {
		t.Fatalf("empty targets: %+v", apps)
	}
}

func TestBriefAppsFaultArms(t *testing.T) {
	boom := errors.New("storage offline")
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom))
	if _, err := db.BriefApps(); !errors.Is(err, boom) {
		t.Fatalf("listing fault: %v", err)
	}
	// A row that cannot scan surfaces as an error.
	db, _ = scriptDB(t, DialectSQLite, stepRows([]driver.Value{"her_a"}))
	if _, err := db.BriefApps(); err == nil {
		t.Fatal("undecodable target row must surface")
	}
	// An iteration error after a good row surfaces through rows.Err.
	db, _ = scriptDB(t, DialectSQLite, stepRowsNextErr([]driver.Value{"her_a", "订单服务", "owner"}, boom))
	if _, err := db.BriefApps(); !errors.Is(err, boom) {
		t.Fatalf("iteration fault: %v", err)
	}
}

// APP-M5-01: the failure ranking merges identical captured messages per
// provider, ranks count-descending and breaks ties provider-then-message
// ascending. Delivered and in-flight rows stay out.
func TestAppDeliveryErrorTop(t *testing.T) {
	db := newEventsDB(t)
	anchor := time.Unix(1764900000, 0)
	mk := func(id, status, prov, msg string, age time.Duration) {
		insertBriefDelivery(t, db, id, status, prov, msg, anchor.Add(age))
	}
	mk("e1", "failed", "webhook", "dial tcp: timeout", time.Hour)
	mk("e2", "failed", "webhook", "dial tcp: timeout", 2*time.Hour)
	mk("e3", "dead", "webhook", "attempts exhausted", 3*time.Hour)
	mk("e4", "failed", "email", "smtp 550 mailbox unavailable", 4*time.Hour)
	mk("e5", "failed", "email", "dial tcp: timeout", 5*time.Hour)
	mk("e6", "delivered", "webhook", "", 6*time.Hour)
	mk("e7", "delivering", "email", "", 7*time.Hour)
	mk("e8", "failed", "webhook", "", 8*time.Hour)

	q := &AppDeliveryStatsQuery{AppID: "her_a", Since: anchor, Until: anchor.Add(24 * time.Hour)}
	got, err := db.AppDeliveryErrorTop(q, 10)
	if err != nil {
		t.Fatalf("error top: %v", err)
	}
	want := []brief.ErrorRow{
		{Provider: "webhook", LastError: "dial tcp: timeout", Count: 2},
		{Provider: "email", LastError: "dial tcp: timeout", Count: 1},
		{Provider: "email", LastError: "smtp 550 mailbox unavailable", Count: 1},
		{Provider: "webhook", LastError: "", Count: 1},
		{Provider: "webhook", LastError: "attempts exhausted", Count: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking: got %+v, want %+v", got, want)
	}

	// The limit clamps from the top; zero refuses.
	top2, err := db.AppDeliveryErrorTop(q, 2)
	if err != nil {
		t.Fatalf("clamped top: %v", err)
	}
	if len(top2) != 2 || top2[0] != want[0] || top2[1] != want[1] {
		t.Fatalf("clamped: %+v", top2)
	}
	if _, err := db.AppDeliveryErrorTop(q, 0); err == nil {
		t.Fatal("zero limit must refuse")
	}

	// A window with no failures answers an empty non-nil slice.
	quiet := &AppDeliveryStatsQuery{AppID: "her_a", Since: anchor.Add(48 * time.Hour), Until: anchor.Add(72 * time.Hour)}
	none, err := db.AppDeliveryErrorTop(quiet, 5)
	if err != nil {
		t.Fatalf("quiet top: %v", err)
	}
	if none == nil || len(none) != 0 {
		t.Fatalf("quiet ranking: %+v", none)
	}

	// A NULL message groups on its own and reads back as the empty
	// string (rendered 未知错误).
	_, err = db.sql.Exec(`INSERT INTO app_deliveries
		(id, app_id, provider, status, created_at, updated_at)
		VALUES ('e9', 'her_a', 'email', 'failed', ?, ?)`,
		anchor.Add(9*time.Hour).Unix(), anchor.Add(10*time.Hour).Unix())
	if err != nil {
		t.Fatalf("insert null-message row: %v", err)
	}
	withNull, err := db.AppDeliveryErrorTop(q, 10)
	if err != nil {
		t.Fatalf("null top: %v", err)
	}
	nulls := 0
	for _, r := range withNull {
		if r.Provider == "email" && r.LastError == "" {
			nulls++
		}
	}
	if nulls != 1 {
		t.Fatalf("null message row missing: %+v", withNull)
	}
}

func TestAppDeliveryErrorTopFaultArms(t *testing.T) {
	boom := errors.New("storage offline")
	q := &AppDeliveryStatsQuery{
		AppID: "her_a", Since: time.Unix(1764900000, 0), Until: time.Unix(1764903600, 0)}
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom))
	if _, err := db.AppDeliveryErrorTop(q, 5); !errors.Is(err, boom) {
		t.Fatalf("query fault: %v", err)
	}
	db, _ = scriptDB(t, DialectSQLite, stepRows([]driver.Value{"email"}))
	if _, err := db.AppDeliveryErrorTop(q, 5); err == nil {
		t.Fatal("undecodable row must surface")
	}
	db, _ = scriptDB(t, DialectSQLite, stepRowsNextErr(
		[]driver.Value{"email", "smtp 550", int64(2)}, boom))
	if _, err := db.AppDeliveryErrorTop(q, 5); !errors.Is(err, boom) {
		t.Fatalf("iteration fault: %v", err)
	}
}

// APP-M5-01: suppressed events are the window's event rows that never
// grew deliveries — the dedup gate's interceptions. Window bounds are
// the same [since, until) half-open cut the stats faces use.
func TestAppSuppressedEvents(t *testing.T) {
	db := newEventsDB(t)
	anchor := time.Unix(1764900000, 0)
	since, until := anchor, anchor.Add(24*time.Hour)
	for _, ev := range []*AppEvent{
		{ID: "evt_in", AppID: "her_a", Kind: "notify", CreatedAt: anchor.Add(2 * time.Hour)},
		{ID: "evt_hit", AppID: "her_a", Kind: "notify", CreatedAt: anchor.Add(3 * time.Hour)},
		{ID: "evt_since", AppID: "her_a", Kind: "notify", CreatedAt: since},
		{ID: "evt_until", AppID: "her_a", Kind: "notify", CreatedAt: until},
		{ID: "evt_out", AppID: "her_a", Kind: "notify", CreatedAt: anchor.Add(-time.Hour)},
		{ID: "evt_other", AppID: "sibling", Kind: "notify", CreatedAt: anchor.Add(2 * time.Hour)},
	} {
		if err := db.SaveAppEvent(ev); err != nil {
			t.Fatalf("insert event %s: %v", ev.ID, err)
		}
	}
	if err := db.SaveAppDeliveries([]*AppDelivery{{ID: "dh", AppID: "her_a", Provider: "webhook",
		Status: "delivered", EventID: "evt_hit", CreatedAt: anchor.Add(3 * time.Hour),
		UpdatedAt: anchor.Add(4 * time.Hour)}}); err != nil {
		t.Fatalf("insert delivery: %v", err)
	}

	n, err := db.AppSuppressedEvents("her_a", since, until)
	if err != nil {
		t.Fatalf("suppressed: %v", err)
	}
	// evt_in and evt_at_since count; the dispatched, out-of-window,
	// at-until and sibling-app rows do not.
	if n != 2 {
		t.Fatalf("suppressed: want 2, got %d", n)
	}

	// Another app counts its own rows only.
	m, err := db.AppSuppressedEvents("sibling", since, until)
	if err != nil || m != 1 {
		t.Fatalf("sibling suppressed: %d %v", m, err)
	}
	// An app with no events answers zero.
	z, err := db.AppSuppressedEvents("her_none", since, until)
	if err != nil || z != 0 {
		t.Fatalf("empty suppressed: %d %v", z, err)
	}
}

func TestAppSuppressedEventsFaultArm(t *testing.T) {
	boom := errors.New("storage offline")
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom))
	if _, err := db.AppSuppressedEvents("her_a", time.Unix(1764900000, 0), time.Unix(1764903600, 0)); !errors.Is(err, boom) {
		t.Fatalf("count fault: %v", err)
	}
}

// APP-M5-01 acceptance: a fixed window over a seeded history renders
// the §5.2 block — totals, rate, failure side, interception tally,
// channel list, failure TOP and the comparator trend — with every
// missing-data arm exercised by the empty sibling app.
func TestStoreCollectorFixedWindowBrief(t *testing.T) {
	db := newEventsDB(t)
	seedBriefScene(t, db)
	insertBriefApp(t, db, "her_empty", "空应用", "enabled", true)

	spec, win, prev := briefWindow()
	c := StoreCollector{DB: db}

	// Apps feeds the loop its targets — both seeded apps, app_id order.
	targets, err := c.Apps()
	if err != nil {
		t.Fatalf("collector apps: %v", err)
	}
	if want := ([]brief.AppRef{
		{AppID: "her_a", DisplayName: "订单服务", Owner: "owner"},
		{AppID: "her_empty", DisplayName: "空应用", Owner: "owner"},
	}); !reflect.DeepEqual(targets, want) {
		t.Fatalf("collector targets: %+v", targets)
	}

	snap, err := c.Collect(brief.AppRef{AppID: "her_a", DisplayName: "订单服务"}, win, prev)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	// The collector leaves the mode to the loop.
	if snap.Mode != "" {
		t.Fatalf("collector stamped mode: %+v", snap.Mode)
	}
	snap.Mode = spec.Mode
	if snap.Total != 6 || snap.Delivered != 3 || snap.Failed != 2 || snap.Suppressed != 1 {
		t.Fatalf("tallies: %+v", snap)
	}
	if snap.Rate == nil || mathAbs(*snap.Rate-0.6) > 1e-9 {
		t.Fatalf("rate: %+v", snap.Rate)
	}
	if want := ([]brief.NameCount{{Name: "webhook", Count: 4}, {Name: "email", Count: 2}}); !reflect.DeepEqual(snap.Providers, want) {
		t.Fatalf("providers: %+v", snap.Providers)
	}
	if want := ([]brief.ErrorRow{
		{Provider: "email", LastError: "smtp 550 mailbox unavailable", Count: 1},
		{Provider: "webhook", LastError: "dial tcp: timeout", Count: 1},
	}); !reflect.DeepEqual(snap.Errors, want) {
		t.Fatalf("errors: %+v", snap.Errors)
	}
	if snap.Prev == nil || snap.Prev.Total != 2 {
		t.Fatalf("prev: %+v", snap.Prev)
	}

	text := brief.Render(snap, briefCst)
	want := "[Herald 日报] app=订单服务 (her_a)\n" +
		"时间窗: 12-05 09:00 ~ 12-06 09:00\n" +
		"发送 6 ｜ 成功率 60.0% ｜ 失败 2 ｜ 去重拦下 1\n" +
		"渠道: webhook 4 / email 2\n" +
		"失败 TOP: email smtp 550 mailbox unavailable ×1 / webhook dial tcp: timeout ×1\n" +
		"趋势: 较上期 +200.0%"
	if text != want {
		t.Fatalf("render:\n--- got ---\n%s\n--- want ---\n%s", text, want)
	}

	// Without the comparator the trend line drops.
	noPrev, err := c.Collect(brief.AppRef{AppID: "her_a", DisplayName: "订单服务"}, win, nil)
	if err != nil {
		t.Fatalf("collect without prev: %v", err)
	}
	if noPrev.Prev != nil {
		t.Fatalf("prev leaked: %+v", noPrev.Prev)
	}
	if strings.Contains(brief.Render(noPrev, briefCst), "趋势") {
		t.Fatal("nil prev must drop the trend line")
	}

	// The empty sibling: explicit missing-data arms end to end.
	empty, err := c.Collect(brief.AppRef{AppID: "her_empty", DisplayName: "空应用"}, win, prev)
	if err != nil {
		t.Fatalf("collect empty: %v", err)
	}
	if empty.Total != 0 || empty.Rate != nil || len(empty.Providers) != 0 ||
		len(empty.Errors) != 0 || empty.Suppressed != 0 || empty.Prev == nil || empty.Prev.Total != 0 {
		t.Fatalf("empty snapshot: %+v", empty)
	}
	emptyText := brief.Render(empty, briefCst)
	wantEmpty := "[Herald 日报] app=空应用 (her_empty)\n" +
		"时间窗: 12-05 09:00 ~ 12-06 09:00\n" +
		"发送 0（窗口内无投递）"
	if emptyText != wantEmpty {
		t.Fatalf("empty render:\n--- got ---\n%s\n--- want ---\n%s", emptyText, wantEmpty)
	}
}

// StoreCollector faults: each underlying store face failing surfaces as
// a collect error — the loop then skips that app without muting the
// rest.
func TestStoreCollectorFaultArms(t *testing.T) {
	boom := errors.New("storage offline")
	app := brief.AppRef{AppID: "her_a", DisplayName: "订单服务"}
	_, win, prev := briefWindow()

	// Cur stats: the four aggregation queries run first.
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom))
	if _, err := (StoreCollector{DB: db}).Collect(app, win, prev); !errors.Is(err, boom) {
		t.Fatalf("stats fault: %v", err)
	}
	// Suppressed count: after the four stats queries.
	db, _ = scriptDB(t, DialectSQLite, stepRows(), stepRows(), stepRows(), stepRows(), stepFail(boom))
	if _, err := (StoreCollector{DB: db}).Collect(app, win, prev); !errors.Is(err, boom) {
		t.Fatalf("suppressed fault: %v", err)
	}
	// Error top: the suppressed count needs its one COUNT row first.
	db, _ = scriptDB(t, DialectSQLite, stepRows(), stepRows(), stepRows(), stepRows(),
		stepRows([]driver.Value{int64(1)}), stepFail(boom))
	if _, err := (StoreCollector{DB: db}).Collect(app, win, prev); !errors.Is(err, boom) {
		t.Fatalf("error top fault: %v", err)
	}
	// Prev stats: the six window queries succeed, then the comparator's
	// first query fails — Collect runs stats(4), suppressed(1),
	// error top(1), then the prev leg.
	db, _ = scriptDB(t, DialectSQLite,
		stepRows(), stepRows(), stepRows(), stepRows(),
		stepRows([]driver.Value{int64(1)}),
		stepRows(),
		stepFail(boom))
	if _, err := (StoreCollector{DB: db}).Collect(app, win, prev); !errors.Is(err, boom) {
		t.Fatalf("prev stats fault: %v", err)
	}
}

func mathAbs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// PG parity: the briefing faces answer the same shapes through the
// placeholder rewrite — targets, ranking, suppressed count and the
// whole collected snapshot.
func TestPostgresBriefFaces(t *testing.T) {
	dsn := os.Getenv(pgTestDSNEnv)
	if dsn == "" {
		dsn = pgTestDSNDefault
	}
	if !postgresReachable(t, dsn) {
		t.Skipf("postgres unreachable at %s (start deploy/postgres-compose.yml to run this leg)", dsn)
	}
	pg, err := OpenDialect(DialectPostgres, dsn)
	if err != nil {
		t.Fatalf("OpenDialect(postgres): %v", err)
	}
	defer func() { _ = pg.Close() }()
	if _, err := pg.sql.Exec(`TRUNCATE TABLE users, apps, app_events, app_deliveries, app_briefs CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	sqlite := newEventsDB(t)
	seedBriefScene(t, sqlite)
	seedBriefScene(t, pg)

	_, win, prev := briefWindow()

	pgApps, err := pg.BriefApps()
	if err != nil {
		t.Fatalf("pg targets: %v", err)
	}
	sqlApps, err := sqlite.BriefApps()
	if err != nil {
		t.Fatalf("sqlite targets: %v", err)
	}
	if !reflect.DeepEqual(pgApps, sqlApps) {
		t.Fatalf("targets differ:\npg:     %+v\nsqlite: %+v", pgApps, sqlApps)
	}

	pgTop, err := pg.AppDeliveryErrorTop(briefQuery(win), 5)
	if err != nil {
		t.Fatalf("pg error top: %v", err)
	}
	sqlTop, err := sqlite.AppDeliveryErrorTop(briefQuery(win), 5)
	if err != nil {
		t.Fatalf("sqlite error top: %v", err)
	}
	if !reflect.DeepEqual(pgTop, sqlTop) {
		t.Fatalf("error top differs:\npg:     %+v\nsqlite: %+v", pgTop, sqlTop)
	}

	pgSup, err := pg.AppSuppressedEvents("her_a", win.Since, win.Until)
	if err != nil {
		t.Fatalf("pg suppressed: %v", err)
	}
	sqlSup, err := sqlite.AppSuppressedEvents("her_a", win.Since, win.Until)
	if err != nil {
		t.Fatalf("sqlite suppressed: %v", err)
	}
	if pgSup != sqlSup {
		t.Fatalf("suppressed differs: pg %d, sqlite %d", pgSup, sqlSup)
	}

	pgSnap, err := (StoreCollector{DB: pg}).Collect(brief.AppRef{AppID: "her_a", DisplayName: "订单服务", Owner: "owner"}, win, prev)
	if err != nil {
		t.Fatalf("pg collect: %v", err)
	}
	sqlSnap, err := (StoreCollector{DB: sqlite}).Collect(brief.AppRef{AppID: "her_a", DisplayName: "订单服务", Owner: "owner"}, win, prev)
	if err != nil {
		t.Fatalf("sqlite collect: %v", err)
	}
	if !reflect.DeepEqual(pgSnap, sqlSnap) {
		t.Fatalf("snapshots differ:\npg:     %+v\nsqlite: %+v", pgSnap, sqlSnap)
	}

	// APP-M5-02: the ledger claims identically across dialects — first
	// claim true, duplicate false, and both sides see one row.
	for _, db := range []*DB{pg, sqlite} {
		claimed, err := db.ClaimAppBrief("her_a", win.Until, "daily", "sent", "")
		if err != nil || !claimed {
			t.Fatalf("%s first claim: %v %v", db.dialect, claimed, err)
		}
		claimed, err = db.ClaimAppBrief("her_a", win.Until, "daily", "sent", "")
		if err != nil || claimed {
			t.Fatalf("%s duplicate claim: %v %v", db.dialect, claimed, err)
		}
	}
	pgRef, pgOn, err := pg.AppBriefRef("her_a")
	if err != nil {
		t.Fatalf("pg brief ref: %v", err)
	}
	sqlRef, sqlOn, err := sqlite.AppBriefRef("her_a")
	if err != nil {
		t.Fatalf("sqlite brief ref: %v", err)
	}
	if pgRef != sqlRef || pgOn != sqlOn {
		t.Fatalf("brief refs differ:\npg:     %+v %v\nsqlite: %+v %v", pgRef, pgOn, sqlRef, sqlOn)
	}
}

// APP-M5-02: the single-app briefing ref carries the owner username and
// the switch state regardless of the switch — the preview face renders
// for a disabled app too. SetAppBriefEnabled flips the column the
// engine's BriefApps pass reads.
func TestAppBriefRefAndSwitch(t *testing.T) {
	db := newEventsDB(t)
	insertBriefUser(t, db)
	insertBriefApp(t, db, "her_a", "订单服务", "enabled", true)

	ref, on, err := db.AppBriefRef("her_a")
	if err != nil {
		t.Fatalf("brief ref: %v", err)
	}
	if ref.AppID != "her_a" || ref.DisplayName != "订单服务" || ref.Owner != "owner" || !on {
		t.Fatalf("ref: %+v on=%v", ref, on)
	}

	if err := db.SetAppBriefEnabled("her_a", false); err != nil {
		t.Fatalf("toggle off: %v", err)
	}
	apps, err := db.BriefApps()
	if err != nil || len(apps) != 0 {
		t.Fatalf("apps after off: %+v %v", apps, err)
	}
	if _, on, err := db.AppBriefRef("her_a"); err != nil || on {
		t.Fatalf("ref after off: on=%v %v", on, err)
	}

	if err := db.SetAppBriefEnabled("her_a", true); err != nil {
		t.Fatalf("toggle on: %v", err)
	}
	if apps, err := db.BriefApps(); err != nil || len(apps) != 1 {
		t.Fatalf("apps after on: %+v %v", apps, err)
	}

	if _, _, err := db.AppBriefRef("her_none"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown ref: %v", err)
	}
	if err := db.SetAppBriefEnabled("her_none", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown toggle: %v", err)
	}
}

func TestAppBriefRefFaultArms(t *testing.T) {
	boom := errors.New("storage offline")
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom))
	if _, _, err := db.AppBriefRef("her_a"); !errors.Is(err, boom) {
		t.Fatalf("query fault: %v", err)
	}
	// An empty result set is the unknown-id arm, not a storage fault.
	db, _ = scriptDB(t, DialectSQLite, stepRows())
	if _, _, err := db.AppBriefRef("her_a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty result: %v", err)
	}
	// A row that cannot scan surfaces as an error.
	db, _ = scriptDB(t, DialectSQLite, stepRows([]driver.Value{"her_a", "订单服务"}))
	if _, _, err := db.AppBriefRef("her_a"); err == nil {
		t.Fatal("undecodable row must surface")
	}
}

func TestSetAppBriefEnabledFaultArms(t *testing.T) {
	boom := errors.New("storage offline")
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom))
	if err := db.SetAppBriefEnabled("her_a", true); !errors.Is(err, boom) {
		t.Fatalf("exec fault: %v", err)
	}
	// A row-count report failure surfaces too — the switch state must
	// never be guessed.
	db, _ = scriptDB(t, DialectSQLite, stepResultErr(boom))
	if err := db.SetAppBriefEnabled("her_a", true); !errors.Is(err, boom) {
		t.Fatalf("rows-affected fault: %v", err)
	}
}

// APP-M5-02: the send dedup ledger. The first claim owns the window,
// every later claim of the same app×window lands on the existing row
// and gets false; skipped claims carry the diagnosis in detail.
func TestClaimAppBrief(t *testing.T) {
	db := newEventsDB(t)
	until := briefAt(6, 9, 0)
	claimed, err := db.ClaimAppBrief("her_a", until, "daily", "sent", "")
	if err != nil || !claimed {
		t.Fatalf("first claim: %v %v", claimed, err)
	}
	claimed, err = db.ClaimAppBrief("her_a", until, "daily", "sent", "")
	if err != nil || claimed {
		t.Fatalf("duplicate claim: %v %v", claimed, err)
	}
	// A different window is its own row.
	if claimed, err := db.ClaimAppBrief("her_a", briefAt(13, 9, 0), "weekly", "skipped", "owner unbound"); err != nil || !claimed {
		t.Fatalf("second window claim: %v %v", claimed, err)
	}
	var mode, status, detail string
	if err := db.queryRow(`SELECT mode, status, detail FROM app_briefs WHERE app_id = ? AND window_until = ?`,
		"her_a", briefAt(13, 9, 0).Unix()).Scan(&mode, &status, &detail); err != nil {
		t.Fatalf("read skipped row: %v", err)
	}
	if mode != "weekly" || status != "skipped" || detail != "owner unbound" {
		t.Fatalf("skipped row: %s %s %s", mode, status, detail)
	}
	if n := len(briefAppsRows(t, db)); n != 2 {
		t.Fatalf("ledger rows: %d", n)
	}
}

func briefAppsRows(t *testing.T, db *DB) [][]string {
	t.Helper()
	rows, err := db.query(`SELECT app_id, status FROM app_briefs ORDER BY window_until`)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out [][]string
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			t.Fatalf("scan ledger: %v", err)
		}
		out = append(out, []string{id, status})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("ledger rows: %v", err)
	}
	return out
}

func TestClaimAppBriefFaultArms(t *testing.T) {
	boom := errors.New("storage offline")
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom))
	if _, err := db.ClaimAppBrief("her_a", time.Unix(1764900000, 0), "daily", "sent", ""); !errors.Is(err, boom) {
		t.Fatalf("exec fault: %v", err)
	}
	db, _ = scriptDB(t, DialectSQLite, stepResultErr(boom))
	if _, err := db.ClaimAppBrief("her_a", time.Unix(1764900000, 0), "daily", "sent", ""); !errors.Is(err, boom) {
		t.Fatalf("rows-affected fault: %v", err)
	}
	// The postgres branch runs the same claim through the placeholder
	// rewrite: one inserted row answers true.
	pg, _ := scriptDB(t, DialectPostgres, scriptedStep{resultRows: 1})
	if claimed, err := pg.ClaimAppBrief("her_a", time.Unix(1764900000, 0), "daily", "sent", ""); err != nil || !claimed {
		t.Fatalf("pg claim: %v %v", claimed, err)
	}
	// Zero rows means another trigger owns the window.
	pg, _ = scriptDB(t, DialectPostgres, scriptedStep{})
	if claimed, err := pg.ClaimAppBrief("her_a", time.Unix(1764900000, 0), "daily", "sent", ""); err != nil || claimed {
		t.Fatalf("pg duplicate: %v %v", claimed, err)
	}
}

// The ledger ages on window_until with the stats it summarizes: a
// window that closed past the horizon goes, the fresh one stays.
func TestBriefLedgerAgesWithHistory(t *testing.T) {
	db := newEventsDB(t)
	insertBriefUser(t, db)
	insertBriefApp(t, db, "her_a", "订单服务", "enabled", true)
	stale := time.Now().Add(-8 * 24 * time.Hour)
	if claimed, err := db.ClaimAppBrief("her_a", stale, "daily", "sent", ""); err != nil || !claimed {
		t.Fatalf("stale claim: %v %v", claimed, err)
	}
	if claimed, err := db.ClaimAppBrief("her_a", time.Now(), "daily", "sent", ""); err != nil || !claimed {
		t.Fatalf("fresh claim: %v %v", claimed, err)
	}
	stats, err := db.CleanupExpiredHistory(7)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if stats.Briefs != 1 {
		t.Fatalf("briefs reaped: %d", stats.Briefs)
	}
	if rows := briefAppsRows(t, db); len(rows) != 1 || rows[0][1] != "sent" {
		t.Fatalf("remaining rows: %+v", rows)
	}
}
