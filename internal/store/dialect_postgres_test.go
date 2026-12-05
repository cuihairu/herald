package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/core/auth"
)

// APP-M1-02 acceptance: the postgres dialect migration script must run on a
// real PostgreSQL and the six app-platform tables must round-trip rows with
// their postgres-native types (BOOLEAN, JSONB). The DSN comes from
// HERALD_TEST_PG_DSN (deploy/postgres-compose.yml maps it to host port
// 5433); when no server answers the whole leg skips so CI without a PG
// service stays green while a local compose run exercises it for real.
//
// No build tag on purpose: compile and vet coverage is unconditional, only
// execution is environment-gated at runtime.

const pgTestDSNEnv = "HERALD_TEST_PG_DSN"

const pgTestDSNDefault = "postgres://postgres:postgres@127.0.0.1:5433/postgres?sslmode=disable"

// postgresReachable probes the server with a short deadline; a probe
// failure (compose not up, CI without a PG service) is a skip, not a red.
func postgresReachable(t *testing.T, dsn string) bool {
	t.Helper()
	handle, err := sql.Open(pgDriver, dsn)
	if err != nil {
		return false
	}
	defer func() { _ = handle.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return handle.PingContext(ctx) == nil
}

func TestPostgresMigrations(t *testing.T) {
	dsn := os.Getenv(pgTestDSNEnv)
	if dsn == "" {
		dsn = pgTestDSNDefault
	}
	if !postgresReachable(t, dsn) {
		t.Skipf("postgres unreachable at %s (start deploy/postgres-compose.yml to run this leg)", dsn)
	}

	db, err := OpenDialect(DialectPostgres, dsn)
	if err != nil {
		t.Fatalf("OpenDialect(postgres): %v", err)
	}
	defer func() { _ = db.Close() }()

	// 1. Every expected table exists: the six app-platform tables plus the
	// two legacy ones the postgres script must carry like the sqlite script.
	wantTables := []string{
		"users", "apps", "app_secrets", "app_events", "app_deliveries", "cleanup_state",
		"api_keys", "user_credentials",
	}
	rows, err := db.sql.Query(`SELECT table_name FROM information_schema.tables
		WHERE table_schema = 'public' AND table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatalf("information_schema query: %v", err)
	}
	gotTables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		gotTables[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate tables: %v", err)
	}
	for _, name := range wantTables {
		if !gotTables[name] {
			t.Errorf("table %q missing after postgres migrations", name)
		}
	}

	// Fresh fixture rows each run: TRUNCATE keeps reruns deterministic
	// without relying on per-run unique ids.
	if _, err := db.sql.Exec(`TRUNCATE TABLE users, apps, app_secrets, app_events, app_deliveries, cleanup_state CASCADE`); err != nil {
		t.Fatalf("truncate fixtures: %v", err)
	}

	// 2. Round-trip one row per face: user -> app -> secret -> event ->
	// delivery plus the cleanup watermark, then read them all back.
	fixtures := []struct {
		name string
		stmt string
		args []any
	}{
		{
			"users",
			`INSERT INTO users (user_id, username, password_hash, status, created_at, last_login_at)
			 VALUES ($1, $2, $3, $4, $5, $6)`,
			[]any{"usr_m1_02", "m1-02@example.test", "bcrypt-fixture-hash", "active", int64(1700000000), int64(1700000500)},
		},
		{
			"apps",
			`INSERT INTO apps (app_id, owner_user_id, display_name, environment, signature_enabled, brief_enabled, status, created_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			// signature_enabled=true / brief_enabled=false on purpose: the
			// defaults are the other way round, so this catches a column
			// mapping that silently reads defaults instead of stored values.
			[]any{"her_m1_02", "usr_m1_02", "M1-02 fixture", "default", true, false, "enabled", int64(1700000001)},
		},
		{
			"app_secrets",
			`INSERT INTO app_secrets (id, app_id, secret_hash, summary, scopes, environment, status, created_at, revoked_at, last_used_at)
			 VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8, $9, $10)`,
			[]any{"sec_m1_02", "her_m1_02", "deadbeef" + "0123456789abcdef", "abcd1234",
				`["trigger","query"]`, "default", "active", int64(1700000002), nil, int64(1700000600)},
		},
		{
			"app_events",
			`INSERT INTO app_events (id, app_id, kind, target, urgency, title, created_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			[]any{"evt_m1_02", "her_m1_02", "build.finished", "app-x", "high", "Build 42 finished", int64(1700000003)},
		},
		{
			"app_deliveries",
			`INSERT INTO app_deliveries (id, app_id, provider, status, level, retry_count, last_error, audience_id, category, source, event_id, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
			[]any{"dlv_m1_02", "her_m1_02", "webhook", "success", "info", 2, "timeout on try 2, recovered",
				"aud_ops", "deploy", "ci", "evt_m1_02", int64(1700000004), int64(1700000104)},
		},
		{
			"cleanup_state",
			`INSERT INTO cleanup_state (table_name, last_run_at) VALUES ($1, $2)`,
			[]any{"app_deliveries", int64(1700009999)},
		},
	}
	for _, fx := range fixtures {
		if _, err := db.sql.Exec(fx.stmt, fx.args...); err != nil {
			t.Fatalf("insert %s: %v", fx.name, err)
		}
	}

	// 3. Read back and verify the field mapping, BOOLEAN and JSONB included.
	var (
		sigEnabled, briefEnabled bool
		appStatus                string
		appCreated               int64
	)
	if err := db.sql.QueryRow(
		`SELECT signature_enabled, brief_enabled, status, created_at FROM apps WHERE app_id = $1`, "her_m1_02",
	).Scan(&sigEnabled, &briefEnabled, &appStatus, &appCreated); err != nil {
		t.Fatalf("read apps: %v", err)
	}
	if !sigEnabled || briefEnabled {
		t.Errorf("apps booleans round-trip wrong: signature_enabled=%v brief_enabled=%v, want true/false", sigEnabled, briefEnabled)
	}
	if appStatus != "enabled" || appCreated != 1700000001 {
		t.Errorf("apps scalars wrong: status=%q created_at=%d", appStatus, appCreated)
	}

	var scopesRaw string
	var secretStatus string
	if err := db.sql.QueryRow(
		`SELECT scopes, status FROM app_secrets WHERE id = $1`, "sec_m1_02",
	).Scan(&scopesRaw, &secretStatus); err != nil {
		t.Fatalf("read app_secrets: %v", err)
	}
	var scopes []string
	if err := json.Unmarshal([]byte(scopesRaw), &scopes); err != nil {
		t.Fatalf("scopes is not valid JSON: %v (raw %q)", err, scopesRaw)
	}
	// Compare as a parsed value: jsonb normalizes spacing, so the exact
	// stored text is not guaranteed to come back byte-identical.
	if !reflect.DeepEqual(scopes, []string{"trigger", "query"}) {
		t.Errorf("scopes round-trip wrong: got %#v, want [trigger query]", scopes)
	}
	if secretStatus != "active" {
		t.Errorf("app_secrets status wrong: got %q", secretStatus)
	}

	var (
		kind, target, urgency, title string
		eventCreated                 int64
	)
	if err := db.sql.QueryRow(
		`SELECT kind, target, urgency, title, created_at FROM app_events WHERE id = $1`, "evt_m1_02",
	).Scan(&kind, &target, &urgency, &title, &eventCreated); err != nil {
		t.Fatalf("read app_events: %v", err)
	}
	if kind != "build.finished" || target != "app-x" || urgency != "high" || title != "Build 42 finished" || eventCreated != 1700000003 {
		t.Errorf("app_events round-trip wrong: kind=%q target=%q urgency=%q title=%q created_at=%d",
			kind, target, urgency, title, eventCreated)
	}

	var (
		provider, status, level, lastError string
		retryCount                         int
		deliveryUpdated                    int64
	)
	if err := db.sql.QueryRow(
		`SELECT provider, status, level, retry_count, last_error, updated_at FROM app_deliveries WHERE id = $1`, "dlv_m1_02",
	).Scan(&provider, &status, &level, &retryCount, &lastError, &deliveryUpdated); err != nil {
		t.Fatalf("read app_deliveries: %v", err)
	}
	if provider != "webhook" || status != "success" || level != "info" || retryCount != 2 ||
		lastError != "timeout on try 2, recovered" || deliveryUpdated != 1700000104 {
		t.Errorf("app_deliveries round-trip wrong: got (%s %s %s %d %s %d)", provider, status, level, retryCount, lastError, deliveryUpdated)
	}

	var lastRun int64
	if err := db.sql.QueryRow(
		`SELECT last_run_at FROM cleanup_state WHERE table_name = $1`, "app_deliveries",
	).Scan(&lastRun); err != nil {
		t.Fatalf("read cleanup_state: %v", err)
	}
	if lastRun != 1700009999 {
		t.Errorf("cleanup_state round-trip wrong: got %d", lastRun)
	}

	// 4. Legacy tables stay usable through the same dialect path. Direct
	// statement here because the legacy CRUD methods still bind sqlite-era
	// `?` placeholders; dialect-wide placeholder normalization is a later
	// M1 item, and this leg's contract is the schema, not that rewrite.
	var legacyID, legacyName string
	var legacyCreated int64
	var legacyRevoked int
	if _, err := db.sql.Exec(
		`INSERT INTO api_keys (id, name, prefix, hash, created_at, revoked) VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (hash) DO UPDATE SET name = EXCLUDED.name`,
		"key_m1_02", "m1-02-postgres", "wm_m102fix", "m102fixturehash", int64(1700000100), 0,
	); err != nil {
		t.Fatalf("insert api_keys on postgres leg: %v", err)
	}
	if err := db.sql.QueryRow(
		`SELECT id, name, created_at, revoked FROM api_keys WHERE hash = $1`, "m102fixturehash",
	).Scan(&legacyID, &legacyName, &legacyCreated, &legacyRevoked); err != nil {
		t.Fatalf("read api_keys on postgres leg: %v", err)
	}
	if legacyID != "key_m1_02" || legacyName != "m1-02-postgres" || legacyCreated != 1700000100 || legacyRevoked != 0 {
		t.Errorf("legacy api_keys round-trip wrong: got (%s %s %d %d)", legacyID, legacyName, legacyCreated, legacyRevoked)
	}
}

// TestPostgresCreateUser is the registration-face leg (APP-M2-01): the
// users-table write path and, critically, the unique-violation mapping —
// postgres reports "duplicate key value violates unique constraint" while
// sqlite reports "UNIQUE constraint failed", so ErrUsernameTaken must come
// back on both.
func TestPostgresCreateUser(t *testing.T) {
	dsn := os.Getenv(pgTestDSNEnv)
	if dsn == "" {
		dsn = pgTestDSNDefault
	}
	if !postgresReachable(t, dsn) {
		t.Skipf("postgres unreachable at %s (start deploy/postgres-compose.yml to run this leg)", dsn)
	}

	db, err := OpenDialect(DialectPostgres, dsn)
	if err != nil {
		t.Fatalf("OpenDialect(postgres): %v", err)
	}
	defer func() { _ = db.Close() }()

	if _, err := db.sql.Exec(`TRUNCATE TABLE users CASCADE`); err != nil {
		t.Fatalf("truncate users: %v", err)
	}

	if err := db.CreateUser("pg-m2-01@example.test", "$2$bcrypt-fixture", UserStatusPending); err != nil {
		t.Fatalf("create on pg: %v", err)
	}
	status, ok, err := db.UserStatus("pg-m2-01@example.test")
	if err != nil || !ok || status != UserStatusPending {
		t.Fatalf("status on pg: ok=%v status=%q err=%v", ok, status, err)
	}
	if err := db.CreateUser("pg-m2-01@example.test", "$2$other", UserStatusActive); !errors.Is(err, auth.ErrUsernameTaken) {
		t.Fatalf("duplicate on pg: expected auth.ErrUsernameTaken, got %v", err)
	}
}

// TestPostgresConcurrentRotationCeiling (APP-M1-08): N concurrent mints
// against one app must land at most two active secrets — the READ
// COMMITTED count race is closed by the per-app SELECT ... FOR UPDATE row
// lock the existence check takes, and the surviving keys round-trip
// through the loader (restart consistency: a fresh registry authenticates
// exactly the rows the store holds).
func TestPostgresConcurrentRotationCeiling(t *testing.T) {
	dsn := os.Getenv(pgTestDSNEnv)
	if dsn == "" {
		dsn = pgTestDSNDefault
	}
	if !postgresReachable(t, dsn) {
		t.Skipf("postgres unreachable at %s (start deploy/postgres-compose.yml to run this leg)", dsn)
	}

	db, err := OpenDialect(DialectPostgres, dsn)
	if err != nil {
		t.Fatalf("OpenDialect(postgres): %v", err)
	}
	defer func() { _ = db.Close() }()

	if _, err := db.sql.Exec(`TRUNCATE TABLE users, apps, app_secrets, api_keys, user_credentials CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	// The postgres FK wants a real owner row.
	if _, err := db.sql.Exec(
		`INSERT INTO users (user_id, username, password_hash, status, created_at) VALUES ($1, $2, $3, $4, $5)`,
		"usr_pg_m108", "m1-08@example.test", "$2$bcrypt-fixture", "active", int64(1700000000),
	); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	created, err := db.CreateAppWithSecret("usr_pg_m108", "Ceiling App")
	if err != nil {
		t.Fatalf("create app: %v", err)
	}
	// Drop the birth key so the ceiling allows exactly two concurrent
	// mints; every further contender must see ErrSecretLimit.
	if err := db.RevokeAppSecret(created.Info.AppID, "sec_"+sha256Hex(created.Secret)[:16]); err != nil {
		t.Fatalf("revoke birth: %v", err)
	}

	const contenders = 8
	type result struct {
		secret string
		err    error
	}
	results := make(chan result, contenders)
	for i := 0; i < contenders; i++ {
		go func() {
			minted, err := db.CreateAppSecret(created.Info.AppID)
			if err != nil {
				results <- result{err: err}
				return
			}
			results <- result{secret: minted.Secret}
		}()
	}
	var winners []string
	var limited, other int
	for i := 0; i < contenders; i++ {
		r := <-results
		switch {
		case r.err == nil:
			winners = append(winners, r.secret)
		case errors.Is(r.err, ErrSecretLimit):
			limited++
		default:
			other++
		}
	}
	if other != 0 {
		t.Fatalf("%d mints failed with unexpected errors", other)
	}
	if len(winners) != maxActiveAppSecrets {
		t.Fatalf("%d concurrent mints landed %d keys, want exactly %d", contenders, len(winners), maxActiveAppSecrets)
	}
	if limited != contenders-len(winners) {
		t.Fatalf("expected %d ceiling refusals, got %d", contenders-len(winners), limited)
	}

	// Restart consistency: the startup loader fold (appplatform.Load,
	// which itself reads these rows) rebuilds a fresh registry that
	// authenticates exactly the keys the store now holds.
	rows, err := db.RuntimeApps()
	if err != nil {
		t.Fatalf("RuntimeApps: %v", err)
	}
	reg, err := apps.NewRegistry(nil)
	if err != nil {
		t.Fatalf("fresh registry: %v", err)
	}
	for _, row := range rows {
		tokens := make([]apps.HashToken, 0, len(row.Secrets))
		for _, s := range row.Secrets {
			tokens = append(tokens, apps.HashToken{SecretHash: s.SecretHash})
		}
		if err := reg.AddApp(apps.RuntimeApp{Name: row.AppID, Disabled: row.Disabled}, tokens); err != nil {
			t.Fatalf("reload fold: %v", err)
		}
	}
	for _, secret := range winners {
		if _, ok := reg.Authenticate(created.Info.AppID, secret); !ok {
			t.Errorf("surviving key refuses after reload")
		}
	}
	if _, ok := reg.Authenticate(created.Info.AppID, created.Secret); ok {
		t.Errorf("revoked birth key authenticates after reload")
	}
}

// TestPostgresAppEventFaces (APP-M3-05) runs the event writer and the
// event→delivery linkage on the real postgres: the ON CONFLICT DO
// NOTHING shape under the dialect's placeholder rewriting, the
// first-acceptance-wins rule, and the fanout read.
func TestPostgresAppEventFaces(t *testing.T) {
	dsn := os.Getenv(pgTestDSNEnv)
	if dsn == "" {
		dsn = pgTestDSNDefault
	}
	if !postgresReachable(t, dsn) {
		t.Skipf("postgres unreachable at %s (start deploy/postgres-compose.yml to run this leg)", dsn)
	}

	db, err := OpenDialect(DialectPostgres, dsn)
	if err != nil {
		t.Fatalf("OpenDialect(postgres): %v", err)
	}
	defer func() { _ = db.Close() }()

	if _, err := db.sql.Exec(`TRUNCATE TABLE app_events, app_deliveries`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	stamp := time.Unix(1764900000, 0)
	if err := db.SaveAppEvent(&AppEvent{ID: "pg_evt_1", AppID: "her_pg_events",
		Kind: "deploy", Target: "user.alice", Urgency: "urgent", Title: "first", CreatedAt: stamp}); err != nil {
		t.Fatalf("save: %v", err)
	}
	// The repeat push of the same outbox id keeps the first acceptance.
	if err := db.SaveAppEvent(&AppEvent{ID: "pg_evt_1", AppID: "her_pg_events",
		Kind: "deploy", Title: "repeat", CreatedAt: stamp.Add(time.Hour)}); err != nil {
		t.Fatalf("repeat save: %v", err)
	}
	got, err := db.AppEventByID("pg_evt_1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.Title != "first" || !got.CreatedAt.Equal(stamp.UTC()) {
		t.Fatalf("repeat clobbered the first acceptance: %+v", got)
	}

	list, err := db.AppEventsByApp("her_pg_events", 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 || list[0].ID != "pg_evt_1" || list[0].Kind != "deploy" || list[0].Target != "user.alice" {
		t.Fatalf("pg list: %+v", list)
	}

	var batch []*AppDelivery
	for i, ev := range []string{"pg_evt_1", "pg_evt_1", "pg_evt_2"} {
		batch = append(batch, &AppDelivery{ID: fmt.Sprintf("pg_del_%d", i), AppID: "her_pg_events",
			Provider: "webhook", Status: "delivered", EventID: ev, Source: "app:her_pg_events",
			CreatedAt: stamp.Add(time.Duration(i) * time.Second), UpdatedAt: stamp})
	}
	if err := db.SaveAppDeliveries(batch); err != nil {
		t.Fatalf("seed deliveries: %v", err)
	}
	linked, err := db.AppDeliveriesByEvent("her_pg_events", "pg_evt_1", 0)
	if err != nil {
		t.Fatalf("by event: %v", err)
	}
	if len(linked) != 2 || linked[0].ID != "pg_del_0" || linked[1].ID != "pg_del_1" {
		t.Fatalf("pg fanout: want [pg_del_0 pg_del_1], got %+v", linked)
	}

	// APP-M3-03: the merged read's dynamic WHERE + ORDER BY under the
	// dialect's placeholder rewriting — the source boundary lands, and
	// the equal updated_at stamps split by id DESC.
	listed, err := db.ListAppDeliveries(&AppDeliveryFilter{
		Source: "app:her_pg_events", Status: "delivered"})
	if err != nil {
		t.Fatalf("list deliveries: %v", err)
	}
	if len(listed) != 3 || listed[0].ID != "pg_del_2" || listed[2].ID != "pg_del_0" {
		t.Fatalf("pg deliveries order: %+v", listed)
	}
}

// TestPostgresHistoryCleanup (APP-M3-02) runs the retention pass on the
// real postgres: the batched DELETE with the seam's placeholder
// rewriting, the delayed-write semantics, the cleanup_state watermark,
// and the time indexes the migration adds for this scan — the compose
// database predates the addition, so their presence here proves the
// IF NOT EXISTS script extends an already-migrated schema.
func TestPostgresHistoryCleanup(t *testing.T) {
	dsn := os.Getenv(pgTestDSNEnv)
	if dsn == "" {
		dsn = pgTestDSNDefault
	}
	if !postgresReachable(t, dsn) {
		t.Skipf("postgres unreachable at %s (start deploy/postgres-compose.yml to run this leg)", dsn)
	}

	db, err := OpenDialect(DialectPostgres, dsn)
	if err != nil {
		t.Fatalf("OpenDialect(postgres): %v", err)
	}
	defer func() { _ = db.Close() }()

	if _, err := db.sql.Exec(`TRUNCATE TABLE app_events, app_deliveries, cleanup_state`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	now := time.Now()
	old := now.Add(-8 * 24 * time.Hour).Unix()
	fresh := now.Add(-24 * time.Hour).Unix()

	insertEvent(t, db, "pg_ev_old", "her_pg_cleanup", old)
	insertEvent(t, db, "pg_ev_new", "her_pg_cleanup", fresh)
	stale := &AppDelivery{ID: "pg_del_old", AppID: "her_pg_cleanup", Provider: "p", Status: "delivered",
		CreatedAt: time.Unix(old, 0), UpdatedAt: time.Unix(old, 0)}
	live := &AppDelivery{ID: "pg_del_new", AppID: "her_pg_cleanup", Provider: "p", Status: "delivered",
		CreatedAt: time.Unix(fresh, 0), UpdatedAt: time.Unix(fresh, 0)}
	if err := db.SaveAppDeliveries([]*AppDelivery{stale, live}); err != nil {
		t.Fatalf("seed deliveries: %v", err)
	}

	stats, err := db.CleanupExpiredHistory(7)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if stats.Events != 1 || stats.Deliveries != 1 {
		t.Fatalf("pg cleanup removed events=%d deliveries=%d, want 1/1", stats.Events, stats.Deliveries)
	}
	if eventExists(t, db, "pg_ev_old") {
		t.Error("expired event survived the pg pass")
	}
	if !eventExists(t, db, "pg_ev_new") {
		t.Error("fresh event deleted on pg")
	}
	if _, err := db.AppDeliveryByID("pg_del_old"); err != ErrNotFound {
		t.Errorf("expired delivery: err=%v, want ErrNotFound", err)
	}
	if _, err := db.AppDeliveryByID("pg_del_new"); err != nil {
		t.Errorf("fresh delivery lost on pg: %v", err)
	}

	for _, table := range []string{eventsTable, deliveriesTable} {
		at, err := db.CleanupState(table)
		if err != nil {
			t.Fatalf("pg watermark %s: %v", table, err)
		}
		if diff := time.Since(at); diff < -time.Minute || diff > time.Minute {
			t.Errorf("pg watermark %s drifted: %v from now", table, diff)
		}
	}

	for _, idx := range []string{"idx_app_events_created_at", "idx_app_deliveries_updated_at"} {
		var one int
		if err := db.queryRow(`SELECT 1 FROM pg_indexes WHERE indexname = ?`, idx).Scan(&one); err != nil {
			t.Errorf("retention index %s missing after migration: %v", idx, err)
		}
	}
}
