package store

import (
	"database/sql/driver"
	"errors"
	"math"
	"os"
	"reflect"
	"testing"
	"time"
)

// seedStats rows a delivery history with distinct shapes: three
// statuses, two providers, two levels, spread across a three-day span
// so the series carries both filled and empty buckets.
func seedStats(t *testing.T, db *DB, prefix string, anchor time.Time) {
	t.Helper()
	mk := func(id, status, prov, level string, age time.Duration) *AppDelivery {
		return &AppDelivery{ID: prefix + id, AppID: "demo", Provider: prov,
			Status: status, Level: level, AudienceID: "user.alice", Category: "deploy",
			Source: "app:demo", CreatedAt: anchor.Add(age), UpdatedAt: anchor.Add(age + time.Hour)}
	}
	batch := []*AppDelivery{
		// Day 0, hour 1: two delivered on webhook (one error, one warn).
		mk("a", "delivered", "webhook", "error", time.Hour),
		mk("b", "delivered", "webhook", "warn", time.Hour+time.Minute),
		// Day 0, hour 3: one failed on email.
		mk("c", "failed", "email", "error", 3*time.Hour),
		// Day 1: one dead, one delivered.
		mk("d", "dead", "webhook", "error", 24*time.Hour),
		mk("e", "delivered", "email", "warn", 25*time.Hour),
		// Day 2, hour 2: one delivered — hours 0/1/3+ of day 2 stay empty.
		mk("f", "delivered", "webhook", "", 48*time.Hour+2*time.Hour),
	}
	if err := db.SaveAppDeliveries(batch); err != nil {
		t.Fatalf("seed stats: %v", err)
	}
}

// APP-M4-01 acceptance: the SQL aggregation answers the §4.1 shape with
// §3-§6 semantics — buckets split on created_at, empty buckets present
// with zeros, the rate divides delivered by terminal rows only, and a
// non-terminal row counts in total but leaves the rate alone.
func TestAppDeliveryStatsAggregation(t *testing.T) {
	db := newEventsDB(t)
	anchor := time.Unix(1764900000, 0)
	seedStats(t, db, "", anchor)

	since := anchor
	until := anchor.Add(72 * time.Hour)
	got, err := db.AppDeliveryStats(&AppDeliveryStatsQuery{
		AppID: "demo", Since: since, Until: until, Bucket: 24 * time.Hour})
	if err != nil {
		t.Fatalf("stats: %v", err)
	}

	if got.Total != 6 {
		t.Fatalf("total: want 6, got %d (%+v)", got.Total, got)
	}
	if got.ByStatus["delivered"] != 4 || got.ByStatus["failed"] != 1 || got.ByStatus["dead"] != 1 {
		t.Fatalf("by status: %+v", got.ByStatus)
	}
	if got.ByProvider["webhook"] != 4 || got.ByProvider["email"] != 2 {
		t.Fatalf("by provider: %+v", got.ByProvider)
	}
	if got.ByLevel["error"] != 3 || got.ByLevel["warn"] != 2 || got.ByLevel[""] != 1 {
		t.Fatalf("by level (incl. the empty level): %+v", got.ByLevel)
	}

	// The series: three day buckets on exact ts, day 1 carries the
	// dead+delivered pair, success/failed split per §2.
	if len(got.ByDay) != 3 {
		t.Fatalf("series: want 3 day buckets, got %d", len(got.ByDay))
	}
	if got.ByDay[0].TS != since.Unix() || got.ByDay[0].Total != 3 ||
		got.ByDay[0].Success != 2 || got.ByDay[0].Failed != 1 {
		t.Fatalf("day 0: %+v", got.ByDay[0])
	}
	if got.ByDay[1].Total != 2 || got.ByDay[1].Success != 1 || got.ByDay[1].Failed != 1 {
		t.Fatalf("day 1: %+v", got.ByDay[1])
	}
	if got.ByDay[2].Total != 1 || got.ByDay[2].Success != 1 || got.ByDay[2].Failed != 0 {
		t.Fatalf("day 2: %+v", got.ByDay[2])
	}

	// §6: 4 delivered / 6 terminal = 2/3.
	if got.SuccessRate == nil || math.Abs(*got.SuccessRate-2.0/3.0) > 1e-9 {
		t.Fatalf("success rate: want 2/3, got %v", got.SuccessRate)
	}

	// Hour buckets over day 0 only: the two hour-1 rows share a bucket,
	// hour 0 and hour 2 answer as explicit zero buckets.
	got, err = db.AppDeliveryStats(&AppDeliveryStatsQuery{
		AppID: "demo", Since: since, Until: since.Add(4 * time.Hour), Bucket: time.Hour})
	if err != nil {
		t.Fatalf("hourly stats: %v", err)
	}
	if len(got.ByDay) != 4 {
		t.Fatalf("hour series: want 4 buckets, got %d", len(got.ByDay))
	}
	if got.ByDay[1].Total != 2 || got.ByDay[0].Total != 0 || got.ByDay[2].Total != 0 || got.ByDay[3].Total != 1 {
		t.Fatalf("hour buckets: [0]=%+v [1]=%+v [2]=%+v [3]=%+v",
			got.ByDay[0], got.ByDay[1], got.ByDay[2], got.ByDay[3])
	}

	// Window bounds are [since, until): the until-exact row stays out,
	// the since-exact row counts. The probe pair sits in the empty
	// fifth hour, one second on either side of a 1s window (stamps
	// persist as whole seconds).
	if err := db.SaveAppDeliveries([]*AppDelivery{
		{ID: "edge-in", AppID: "demo", Provider: "email", Status: "delivered",
			Source: "app:demo", CreatedAt: since.Add(5 * time.Hour), UpdatedAt: since.Add(6 * time.Hour)},
		{ID: "edge-out", AppID: "demo", Provider: "email", Status: "delivered",
			Source: "app:demo", CreatedAt: since.Add(5 * time.Hour).Add(time.Second), UpdatedAt: since.Add(6 * time.Hour)},
	}); err != nil {
		t.Fatalf("seed edges: %v", err)
	}
	got, err = db.AppDeliveryStats(&AppDeliveryStatsQuery{
		AppID: "demo", Since: since.Add(5 * time.Hour), Until: since.Add(5 * time.Hour).Add(time.Second), Bucket: time.Hour})
	if err != nil {
		t.Fatalf("edge stats: %v", err)
	}
	if got.Total != 1 {
		t.Fatalf("half-open window: want only the since-exact row, got %d", got.Total)
	}

	// A sibling app stays out entirely.
	got, err = db.AppDeliveryStats(&AppDeliveryStatsQuery{
		AppID: "other", Since: since, Until: until, Bucket: 24 * time.Hour})
	if err != nil {
		t.Fatalf("other app: %v", err)
	}
	if got.Total != 0 {
		t.Fatalf("sibling app leaked into the window: %d", got.Total)
	}
}

// §4: an empty window answers all-zero buckets, empty groupings and a
// null rate — no verdict, not 0%.
func TestAppDeliveryStatsZeroSample(t *testing.T) {
	db := newEventsDB(t)
	since := time.Unix(1764900000, 0)
	got, err := db.AppDeliveryStats(&AppDeliveryStatsQuery{
		AppID: "fresh", Since: since, Until: since.Add(24 * time.Hour), Bucket: time.Hour})
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if got.Total != 0 || len(got.ByDay) != 24 {
		t.Fatalf("zero sample: total=%d buckets=%d", got.Total, len(got.ByDay))
	}
	for i, b := range got.ByDay {
		if b.TS != since.Unix()+int64(i)*3600 || b.Total != 0 {
			t.Fatalf("bucket %d: %+v", i, b)
		}
	}
	if len(got.ByStatus) != 0 || len(got.ByProvider) != 0 || len(got.ByLevel) != 0 {
		t.Fatalf("groupings must be empty, not nil: %+v", got)
	}
	if got.SuccessRate != nil {
		t.Fatalf("zero terminal rows: rate must be null, got %v", *got.SuccessRate)
	}
}

// §6: rows in the window that have no terminal state yet leave the rate
// null while total still counts them.
func TestAppDeliveryStatsZeroTerminal(t *testing.T) {
	db := newEventsDB(t)
	stamp := time.Unix(1764900000, 0)
	if err := db.SaveAppDeliveries([]*AppDelivery{
		{ID: "in-flight", AppID: "demo", Provider: "email", Status: "delivering",
			Source: "app:demo", CreatedAt: stamp, UpdatedAt: stamp},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	got, err := db.AppDeliveryStats(&AppDeliveryStatsQuery{
		AppID: "demo", Since: stamp, Until: stamp.Add(time.Hour), Bucket: time.Hour})
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if got.Total != 1 {
		t.Fatalf("in-flight row must count in total, got %d", got.Total)
	}
	if got.SuccessRate != nil {
		t.Fatalf("no terminal rows: rate must be null, got %v", *got.SuccessRate)
	}
}

// §4 window alignment: the end rounds up to the bucket edge, the start
// rides exactly one window back; day buckets move with the zone, hour
// buckets do not (§4: 1h buckets have no timezone ambiguity).
func TestAlignStatsWindow(t *testing.T) {
	now := time.Date(2026, 12, 5, 14, 32, 17, 0, time.UTC)
	since, until := AlignStatsWindow(now, 24*time.Hour, time.Hour, time.UTC)
	if !until.Equal(time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("hour end: %v", until)
	}
	if !since.Equal(until.Add(-24 * time.Hour)) {
		t.Fatalf("hour start: %v", since)
	}

	// The exact edge needs no rounding — it is already the next bucket.
	since, until = AlignStatsWindow(until, 24*time.Hour, time.Hour, time.UTC)
	if !until.Equal(time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)) {
		t.Fatalf("hour edge end: %v", until)
	}

	// Day buckets: 22:30 in Shanghai rounds to Shanghai midnight, whose
	// absolute stamp is 16:00 UTC — the split moves with the zone.
	sh, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	eve := time.Date(2026, 12, 5, 22, 30, 0, 0, sh)
	since, until = AlignStatsWindow(eve, 7*24*time.Hour, 24*time.Hour, sh)
	wantEnd := time.Date(2026, 12, 6, 0, 0, 0, 0, sh)
	if !until.Equal(wantEnd) {
		t.Fatalf("day end: %v, want %v", until, wantEnd)
	}
	if !since.Equal(wantEnd.AddDate(0, 0, -7)) {
		t.Fatalf("day start: %v", since)
	}
	// The same instant aligned in UTC rounds differently — the boundary
	// is the configured zone's, not the absolute clock's.
	_, untilUTC := AlignStatsWindow(eve, 7*24*time.Hour, 24*time.Hour, time.UTC)
	if untilUTC.Equal(until) {
		t.Fatalf("day boundary must move with the zone: %v == %v", untilUTC, until)
	}
	// A nil zone falls back to UTC.
	sinceNil, untilNil := AlignStatsWindow(now, 24*time.Hour, time.Hour, nil)
	sinceUTC, untilUTC2 := AlignStatsWindow(now, 24*time.Hour, time.Hour, time.UTC)
	if !sinceNil.Equal(sinceUTC) || !untilNil.Equal(untilUTC2) {
		t.Fatalf("nil zone must fall back to UTC: %v/%v", sinceNil, untilNil)
	}
}

// The aggregation's fault arms: the four queries run in order (status,
// provider, level, series), so each scripted step sequence fails exactly
// one position while the earlier ones answer empty. Storage failures and
// row-shape faults surface on every position.
func TestAppDeliveryStatsFaultArms(t *testing.T) {
	boom := errors.New("storage offline")
	win := func() *AppDeliveryStatsQuery {
		return &AppDeliveryStatsQuery{
			AppID: "demo", Since: time.Unix(1764900000, 0),
			Until: time.Unix(1764903600, 0), Bucket: time.Hour}
	}
	// Each dim's storage failure: the dims before it succeed empty.
	for i := 0; i < 3; i++ {
		steps := []scriptedStep{}
		for j := 0; j < i; j++ {
			steps = append(steps, stepRows())
		}
		db, _ := scriptDB(t, DialectSQLite, append(steps, stepFail(boom))...)
		if _, err := db.AppDeliveryStats(win()); !errors.Is(err, boom) {
			t.Fatalf("dim %d fault: %v", i, err)
		}
	}
	// The series query's storage failure: all three dims succeed first.
	db, _ := scriptDB(t, DialectSQLite, stepRows(), stepRows(), stepRows(), stepFail(boom))
	if _, err := db.AppDeliveryStats(win()); !errors.Is(err, boom) {
		t.Fatalf("series fault: %v", err)
	}

	// A group key that cannot scan surfaces as an error.
	db, _ = scriptDB(t, DialectSQLite, stepRows([]driver.Value{"delivered", "not-a-count"}))
	if _, err := db.AppDeliveryStats(win()); err == nil {
		t.Fatal("undecodable count must surface")
	}

	// The series faults: bad row shape and an iteration error, both
	// behind three clean dims.
	badSeries := []driver.Value{int64(0), int64(1), "not-a-count", int64(0)}
	db, _ = scriptDB(t, DialectSQLite, stepRows(), stepRows(), stepRows(), stepRows(badSeries))
	if _, err := db.AppDeliveryStats(win()); err == nil {
		t.Fatal("undecodable series row must surface")
	}
	db, _ = scriptDB(t, DialectSQLite,
		stepRows(), stepRows(), stepRows(),
		stepRowsNextErr([]driver.Value{int64(0), int64(1), int64(1), int64(0)},
			errors.New("iterating offline")))
	if _, err := db.AppDeliveryStats(win()); err == nil {
		t.Fatal("series iteration fault must surface")
	}

	if _, err := db.AppDeliveryStats(&AppDeliveryStatsQuery{Bucket: 0}); err == nil {
		t.Fatal("non-positive bucket must refuse")
	}
}

// APP-M4-01: PG and SQLite answer the same fixed window with the same
// numbers — identical seed, identical result shape (the §4.1 contract is
// dialect-independent; the division-based bucket index needs no
// date_trunc).
func TestPostgresAppDeliveryStats(t *testing.T) {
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
	if _, err := pg.sql.Exec(`TRUNCATE TABLE app_deliveries`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	anchor := time.Unix(1764900000, 0)
	seedStats(t, pg, "", anchor)

	sq := &AppDeliveryStatsQuery{AppID: "demo", Since: anchor, Until: anchor.Add(72 * time.Hour), Bucket: 24 * time.Hour}
	pgStats, err := pg.AppDeliveryStats(sq)
	if err != nil {
		t.Fatalf("pg stats: %v", err)
	}

	// The same rows into sqlite must produce the identical answer.
	sql := newEventsDB(t)
	seedStats(t, sql, "", anchor)
	sqlStats, err := sql.AppDeliveryStats(sq)
	if err != nil {
		t.Fatalf("sqlite stats: %v", err)
	}

	if pgStats.Total != sqlStats.Total || pgStats.SuccessRate == nil ||
		sqlStats.SuccessRate == nil || *pgStats.SuccessRate != *sqlStats.SuccessRate {
		t.Fatalf("pg/sqlite mismatch: total %d vs %d, rate %v vs %v",
			pgStats.Total, sqlStats.Total, pgStats.SuccessRate, sqlStats.SuccessRate)
	}
	for dim, pgMap := range map[string]map[string]int{
		"status": pgStats.ByStatus, "provider": pgStats.ByProvider, "level": pgStats.ByLevel} {
		var sqlMap map[string]int
		switch dim {
		case "status":
			sqlMap = sqlStats.ByStatus
		case "provider":
			sqlMap = sqlStats.ByProvider
		default:
			sqlMap = sqlStats.ByLevel
		}
		if len(pgMap) != len(sqlMap) {
			t.Fatalf("by %s: pg %v vs sqlite %v", dim, pgMap, sqlMap)
		}
		for k, v := range pgMap {
			if sqlMap[k] != v {
				t.Fatalf("by %s[%s]: pg %d vs sqlite %d", dim, k, v, sqlMap[k])
			}
		}
	}
	if len(pgStats.ByDay) != len(sqlStats.ByDay) {
		t.Fatalf("series: pg %d buckets vs sqlite %d", len(pgStats.ByDay), len(sqlStats.ByDay))
	}
	for i, b := range pgStats.ByDay {
		s := sqlStats.ByDay[i]
		if b.TS != s.TS || b.Total != s.Total || b.Success != s.Success || b.Failed != s.Failed {
			t.Fatalf("bucket %d: pg %+v vs sqlite %+v", i, b, s)
		}
	}
}

// APP-M4-03: the per-channel stacked series over the same seed — every
// provider's arrays cover every bucket (zero-filled), providers absent
// from the window stay absent, and the failure side counts failed+dead.
func TestAppDeliveryProviderSeries(t *testing.T) {
	db := newEventsDB(t)
	anchor := time.Unix(1764900000, 0)
	seedStats(t, db, "", anchor)

	since := anchor
	got, err := db.AppDeliveryProviderSeries(&AppDeliveryStatsQuery{
		AppID: "demo", Since: since, Until: since.Add(72 * time.Hour), Bucket: 24 * time.Hour})
	if err != nil {
		t.Fatalf("series: %v", err)
	}
	if len(got.TS) != 3 || got.TS[0] != since.Unix() ||
		got.TS[2] != since.Add(48*time.Hour).Unix() {
		t.Fatalf("timeline: %v", got.TS)
	}
	// webhook: day0 = the delivered pair (a,b), day1 = the dead row
	// (counts on the failure side too), day2 = one delivered.
	wt, wf := got.Total["webhook"], got.Failed["webhook"]
	if wt == nil || wf == nil {
		t.Fatalf("webhook missing from series: %+v", got)
	}
	if wt[0] != 2 || wt[1] != 1 || wt[2] != 1 {
		t.Fatalf("webhook totals: %v", wt)
	}
	if wf[0] != 0 || wf[1] != 1 || wf[2] != 0 {
		t.Fatalf("webhook failures: %v", wf)
	}
	// email: day0 = one failed, day1 = one delivered, day2 zero-filled.
	et, ef := got.Total["email"], got.Failed["email"]
	if et == nil || ef == nil {
		t.Fatalf("email missing from series: %+v", got)
	}
	if et[0] != 1 || et[1] != 1 || et[2] != 0 {
		t.Fatalf("email totals: %v", et)
	}
	if ef[0] != 1 || ef[1] != 0 || ef[2] != 0 {
		t.Fatalf("email failures: %v", ef)
	}
	if len(got.Total) != 2 || len(got.Failed) != 2 {
		t.Fatalf("unexpected providers: %+v", got)
	}

	// Hour buckets over day 0: webhook hour 1 = 2, email hour 3 = 1,
	// hours 0 and 2 zero-filled for both channels.
	got, err = db.AppDeliveryProviderSeries(&AppDeliveryStatsQuery{
		AppID: "demo", Since: since, Until: since.Add(4 * time.Hour), Bucket: time.Hour})
	if err != nil {
		t.Fatalf("hourly series: %v", err)
	}
	if len(got.TS) != 4 {
		t.Fatalf("hour timeline: %v", got.TS)
	}
	wt, et = got.Total["webhook"], got.Total["email"]
	if wt[0] != 0 || wt[1] != 2 || wt[2] != 0 || wt[3] != 0 {
		t.Fatalf("hourly webhook: %v", wt)
	}
	if et[0] != 0 || et[1] != 0 || et[2] != 0 || et[3] != 1 {
		t.Fatalf("hourly email: %v", et)
	}

	// A sibling app answers an empty channel map over the same timeline.
	got, err = db.AppDeliveryProviderSeries(&AppDeliveryStatsQuery{
		AppID: "other", Since: since, Until: until72(since), Bucket: 24 * time.Hour})
	if err != nil {
		t.Fatalf("sibling series: %v", err)
	}
	if len(got.Total) != 0 || len(got.Failed) != 0 || len(got.TS) != 3 {
		t.Fatalf("sibling leak: %+v", got)
	}
}

func until72(since time.Time) time.Time { return since.Add(72 * time.Hour) }

func TestAppDeliveryProviderSeriesFaultArms(t *testing.T) {
	boom := errors.New("storage offline")
	win := func() *AppDeliveryStatsQuery {
		return &AppDeliveryStatsQuery{
			AppID: "demo", Since: time.Unix(1764900000, 0),
			Until: time.Unix(1764903600, 0), Bucket: time.Hour}
	}
	// The stacked query's storage failure.
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom))
	if _, err := db.AppDeliveryProviderSeries(win()); !errors.Is(err, boom) {
		t.Fatalf("series fault: %v", err)
	}
	// A row that cannot scan surfaces as an error.
	db, _ = scriptDB(t, DialectSQLite,
		stepRows([]driver.Value{int64(0), "webhook", "not-a-count", int64(0)}))
	if _, err := db.AppDeliveryProviderSeries(win()); err == nil {
		t.Fatal("undecodable series row must surface")
	}
	// An iteration fault behind a clean first row.
	db, _ = scriptDB(t, DialectSQLite,
		stepRowsNextErr([]driver.Value{int64(0), "webhook", int64(1), int64(0)},
			errors.New("iterating offline")))
	if _, err := db.AppDeliveryProviderSeries(win()); err == nil {
		t.Fatal("series iteration fault must surface")
	}
	if _, err := db.AppDeliveryProviderSeries(&AppDeliveryStatsQuery{Bucket: 0}); err == nil {
		t.Fatal("non-positive bucket must refuse")
	}
}

// APP-M4-03: the failure ranking — failed+dead only (delivered rows
// never rank), highest count first, provider name ascending on ties,
// limit clamps, and an empty window answers an empty (non-nil) ranking.
func TestAppDeliveryFailureTop(t *testing.T) {
	db := newEventsDB(t)
	anchor := time.Unix(1764900000, 0)
	seedStats(t, db, "", anchor)

	since := anchor
	q := &AppDeliveryStatsQuery{AppID: "demo", Since: since, Until: until72(since), Bucket: 24 * time.Hour}
	got, err := db.AppDeliveryFailureTop(q, 5)
	if err != nil {
		t.Fatalf("failure top: %v", err)
	}
	// Seed failures tie at one each (webhook dead, email failed) — the
	// name ascending breaks the tie.
	if len(got) != 2 || got[0].Provider != "email" || got[0].Count != 1 ||
		got[1].Provider != "webhook" || got[1].Count != 1 {
		t.Fatalf("tie order: %+v", got)
	}

	// A second webhook failure puts webhook on top; the four delivered
	// webhook rows still do not rank.
	if err := db.SaveAppDeliveries([]*AppDelivery{
		{ID: "g", AppID: "demo", Provider: "webhook", Status: "failed",
			Source: "app:demo", CreatedAt: since.Add(time.Hour), UpdatedAt: since.Add(2 * time.Hour)},
	}); err != nil {
		t.Fatalf("seed second failure: %v", err)
	}
	got, err = db.AppDeliveryFailureTop(q, 5)
	if err != nil {
		t.Fatalf("failure top after seed: %v", err)
	}
	if len(got) != 2 || got[0].Provider != "webhook" || got[0].Count != 2 ||
		got[1].Provider != "email" || got[1].Count != 1 {
		t.Fatalf("ranking: %+v", got)
	}

	// The limit clamps the ranking.
	got, err = db.AppDeliveryFailureTop(q, 1)
	if err != nil {
		t.Fatalf("clamped failure top: %v", err)
	}
	if len(got) != 1 || got[0].Provider != "webhook" {
		t.Fatalf("clamp: %+v", got)
	}

	// An empty window and a sibling app both answer empty, non-nil.
	empty := &AppDeliveryStatsQuery{AppID: "demo", Since: since, Until: since, Bucket: time.Hour}
	got, err = db.AppDeliveryFailureTop(empty, 5)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty window: %+v (err %v)", got, err)
	}
	got, err = db.AppDeliveryFailureTop(&AppDeliveryStatsQuery{
		AppID: "other", Since: since, Until: until72(since), Bucket: 24 * time.Hour}, 5)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("sibling app: %+v (err %v)", got, err)
	}
}

func TestAppDeliveryFailureTopFaultArms(t *testing.T) {
	boom := errors.New("storage offline")
	win := func() *AppDeliveryStatsQuery {
		return &AppDeliveryStatsQuery{
			AppID: "demo", Since: time.Unix(1764900000, 0),
			Until: time.Unix(1764903600, 0), Bucket: time.Hour}
	}
	// The ranking query's storage failure.
	db, _ := scriptDB(t, DialectSQLite, stepFail(boom))
	if _, err := db.AppDeliveryFailureTop(win(), 5); !errors.Is(err, boom) {
		t.Fatalf("top fault: %v", err)
	}
	// A row that cannot scan surfaces as an error.
	db, _ = scriptDB(t, DialectSQLite, stepRows([]driver.Value{"webhook", "not-a-count"}))
	if _, err := db.AppDeliveryFailureTop(win(), 5); err == nil {
		t.Fatal("undecodable ranking row must surface")
	}
	// An iteration fault behind a clean first row.
	db, _ = scriptDB(t, DialectSQLite,
		stepRowsNextErr([]driver.Value{"webhook", int64(1)}, errors.New("iterating offline")))
	if _, err := db.AppDeliveryFailureTop(win(), 5); err == nil {
		t.Fatal("ranking iteration fault must surface")
	}
	// Both bounds refuse zero.
	if _, err := db.AppDeliveryFailureTop(&AppDeliveryStatsQuery{Bucket: 0}, 5); err == nil {
		t.Fatal("non-positive bucket must refuse")
	}
	if _, err := db.AppDeliveryFailureTop(win(), 0); err == nil {
		t.Fatal("non-positive limit must refuse")
	}
}

// APP-M4-03: the stacked series and the failure ranking answer the same
// fixed window identically on both dialects — the alias-carrying GROUP
// BY, the alias ORDER BY and the parameterized LIMIT all survive the
// postgres placeholder rewrite.
func TestPostgresAppDeliverySeriesAndTop(t *testing.T) {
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
	if _, err := pg.sql.Exec(`TRUNCATE TABLE app_deliveries`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	anchor := time.Unix(1764900000, 0)
	seedStats(t, pg, "", anchor)
	seedStats(t, newEventsDB(t), "", anchor)

	sq := &AppDeliveryStatsQuery{AppID: "demo", Since: anchor, Until: until72(anchor), Bucket: 24 * time.Hour}
	pgSeries, err := pg.AppDeliveryProviderSeries(sq)
	if err != nil {
		t.Fatalf("pg series: %v", err)
	}
	pgTop, err := pg.AppDeliveryFailureTop(sq, 5)
	if err != nil {
		t.Fatalf("pg failure top: %v", err)
	}
	sqlDB := newEventsDB(t)
	seedStats(t, sqlDB, "", anchor)
	sqlSeries, err := sqlDB.AppDeliveryProviderSeries(sq)
	if err != nil {
		t.Fatalf("sqlite series: %v", err)
	}
	sqlTop, err := sqlDB.AppDeliveryFailureTop(sq, 5)
	if err != nil {
		t.Fatalf("sqlite failure top: %v", err)
	}
	if !reflect.DeepEqual(pgSeries, sqlSeries) {
		t.Fatalf("series mismatch:\npg:  %+v\nsql: %+v", pgSeries, sqlSeries)
	}
	if !reflect.DeepEqual(pgTop, sqlTop) {
		t.Fatalf("failure top mismatch:\npg:  %+v\nsql: %+v", pgTop, sqlTop)
	}
}
