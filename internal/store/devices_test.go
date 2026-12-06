package store

import (
	"database/sql"
	"time"
	"errors"
	"os"
	"testing"
)

// §8 设备面（APP-M7-01，契约拍板 4）：注册即 upsert 的四条生命周期臂、
// 列表/解绑/无效标记，外加词表守卫。
func TestUpsertDeviceLifecycle(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	// Fresh register mints a row with the declared shape.
	first, err := db.UpsertDevice("usr_a", PlatformAndroid, "tok-1", EnvProduction, "1.0.0")
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if first.ID == "" || first.Username != "usr_a" || first.Platform != PlatformAndroid ||
		first.Environment != EnvProduction || first.AppVersion != "1.0.0" ||
		first.Status != DeviceStatusActive {
		t.Fatalf("fresh row: %+v", first)
	}
	if first.CreatedAt <= 0 || first.LastSeenAt != first.CreatedAt {
		t.Fatalf("stamps: %+v", first)
	}

	// Same user, same token: refresh in place — same row id, new version.
	same, err := db.UpsertDevice("usr_a", PlatformAndroid, "tok-1", EnvProduction, "1.1.0")
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if same.ID != first.ID || same.AppVersion != "1.1.0" {
		t.Fatalf("refresh must update in place: %+v vs %+v", same, first)
	}

	// Another user with the same token: the row rebids — the latest
	// login owns the device's pushes.
	moved, err := db.UpsertDevice("usr_b", PlatformHarmony, "tok-1", EnvDevelopment, "2.0.0")
	if err != nil {
		t.Fatalf("rebind: %v", err)
	}
	if moved.ID != first.ID || moved.Username != "usr_b" || moved.Environment != EnvDevelopment {
		t.Fatalf("rebind must take the row over: %+v", moved)
	}

	// Invalid token comes back: the row revives.
	if err := db.MarkDeviceInvalid("tok-1"); err != nil {
		t.Fatalf("mark invalid: %v", err)
	}
	revived, err := db.UpsertDevice("usr_b", PlatformHarmony, "tok-1", EnvDevelopment, "2.1.0")
	if err != nil {
		t.Fatalf("revive: %v", err)
	}
	if revived.ID != first.ID || revived.Status != DeviceStatusActive {
		t.Fatalf("re-register must revive an invalid row: %+v", revived)
	}

	// A second device for the same user is a second row.
	second, err := db.UpsertDevice("usr_b", PlatformIOS, "tok-2", EnvProduction, "")
	if err != nil {
		t.Fatalf("second device: %v", err)
	}
	if second.ID == first.ID {
		t.Fatal("distinct tokens must be distinct rows")
	}
	if second.Environment != EnvProduction || second.AppVersion != "" {
		t.Fatalf("second row: %+v", second)
	}
}

func TestListDevicesByUser(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	if _, err := db.UpsertDevice("usr_a", PlatformAndroid, "tok-1", EnvProduction, "1.0"); err != nil {
		t.Fatalf("register 1: %v", err)
	}
	if _, err := db.UpsertDevice("usr_a", PlatformIOS, "tok-2", EnvDevelopment, "1.1"); err != nil {
		t.Fatalf("register 2: %v", err)
	}
	if _, err := db.UpsertDevice("usr_b", PlatformHarmony, "tok-3", EnvProduction, ""); err != nil {
		t.Fatalf("register 3: %v", err)
	}
	if err := db.MarkDeviceInvalid("tok-1"); err != nil {
		t.Fatalf("mark invalid: %v", err)
	}
	// Backdate the first device so the newest-first order has a
	// deterministic sample (two same-second registers tie on created_at).
	if _, err := db.exec(`UPDATE user_devices SET created_at = created_at - 10
		WHERE push_token = 'tok-1'`); err != nil {
		t.Fatalf("backdate: %v", err)
	}

	// Own devices only, invalid rows included for diagnosis.
	got, err := db.ListDevicesByUser("usr_a")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("list = %d rows, want 2 (invalid included)", len(got))
	}
	if got[0].PushToken != "tok-2" || got[1].PushToken != "tok-1" {
		t.Fatalf("order must be newest first: %s, %s", got[0].PushToken, got[1].PushToken)
	}
	if got[1].Status != DeviceStatusInvalid {
		t.Fatalf("invalid row status: %s", got[1].Status)
	}

	// An unknown user lists nothing (non-nil empty).
	none, err := db.ListDevicesByUser("usr_none")
	if err != nil {
		t.Fatalf("empty list: %v", err)
	}
	if none == nil || len(none) != 0 {
		t.Fatalf("unknown user: %+v", none)
	}
}

func TestDeleteDeviceOwnerGate(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	d, err := db.UpsertDevice("usr_a", PlatformAndroid, "tok-1", EnvProduction, "")
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	// Another user's (or an unknown) id: 404-shaped, no existence leak.
	if err := db.DeleteDevice("usr_b", d.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign delete: %v", err)
	}
	if err := db.DeleteDevice("usr_a", "dev_none"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown delete: %v", err)
	}

	if err := db.DeleteDevice("usr_a", d.ID); err != nil {
		t.Fatalf("own delete: %v", err)
	}
	got, err := db.ListDevicesByUser("usr_a")
	if err != nil {
		t.Fatalf("list after delete: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("row survived delete: %+v", got)
	}
}

func TestMarkDeviceInvalidUnknownToken(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	// An unknown token is a no-op: the platform's feedback can lag the
	// user deleting the device themselves.
	if err := db.MarkDeviceInvalid("tok-gone"); err != nil {
		t.Fatalf("unknown token mark: %v", err)
	}
}

func TestDeviceVocabGuards(t *testing.T) {
	for _, p := range []string{PlatformAndroid, PlatformIOS, PlatformHarmony} {
		if !ValidPlatform(p) {
			t.Errorf("platform %q must be valid", p)
		}
	}
	if ValidPlatform("windows") || ValidPlatform("") {
		t.Error("unknown platform must be rejected")
	}
	for _, e := range []string{EnvDevelopment, EnvProduction} {
		if !ValidEnvironment(e) {
			t.Errorf("environment %q must be valid", e)
		}
	}
	if ValidEnvironment("staging") || ValidEnvironment("") {
		t.Error("unknown environment must be rejected")
	}
}

// APP-M7-03 收件人列表的持久半：audience_id ∈ 可见集过滤，新→旧，
// 空集恒空表（不在任何受众的用户什么都看不到）。
func TestListDeliveriesForAudiences(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	base := time.Unix(1764900000, 0)
	mk := func(id, aud string, age time.Duration) *AppDelivery {
		return &AppDelivery{ID: id, AppID: "demo", Provider: "fcm", Status: "delivered",
			Level: "error", AudienceID: aud, Category: "deploy", Source: "app:demo",
			EventID:   "evt-" + id,
			CreatedAt: base.Add(age), UpdatedAt: base.Add(age)}
	}
	seed := []*AppDelivery{
		mk("d-own-old", "alice", -3*time.Hour),
		mk("d-squad", "squad-a", -2*time.Hour),
		mk("d-foreign", "bob", -time.Hour),
		mk("d-own-new", "alice", -30*time.Minute),
	}
	if err := db.SaveAppDeliveries(seed); err != nil {
		t.Fatalf("seed: %v", err)
	}

	got, err := db.ListDeliveriesForAudiences([]string{"alice", "squad-a"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("list = %d rows, want 3 (own two + squad, foreign excluded)", len(got))
	}
	// Newest first: the 30-minute-old own row, then the squad row, then
	// the hour-old own row — bob's newer row never leaks in.
	want := []string{"d-own-new", "d-squad", "d-own-old"}
	for i, id := range want {
		if got[i].ID != id {
			t.Fatalf("row %d = %s, want %s", i, got[i].ID, id)
		}
	}

	// An empty visible set (user in no audience) answers an empty,
	// non-nil list — the face renders "no notifications", not an error.
	none, err := db.ListDeliveriesForAudiences(nil)
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("empty set: %+v, %v", none, err)
	}
}

// scanDevice's error translation is contract surface: ErrNoRows means a
// token the caller thought existed (deviceByToken's reload) and must
// surface as ErrNotFound, while any other scan fault passes through so
// the handlers answer 500 instead of a false 404.
type scanStub struct{ err error }

func (s scanStub) Scan(...any) error { return s.err }

func TestScanDeviceErrorArms(t *testing.T) {
	if d, err := scanDevice(scanStub{err: sql.ErrNoRows}); !errors.Is(err, ErrNotFound) || d != nil {
		t.Fatalf("ErrNoRows must map to ErrNotFound: %+v, %v", d, err)
	}
	fault := errors.New("driver hiccup")
	if d, err := scanDevice(scanStub{err: fault}); !errors.Is(err, fault) || d != nil {
		t.Fatalf("other scan faults must pass through: %+v, %v", d, err)
	}
}

// PG parity: the device faces answer the same shapes through the
// placeholder rewrite — the full lifecycle replays row-identically.
func TestPostgresDeviceFaces(t *testing.T) {
	dsn := os.Getenv(pgTestDSNEnv)
	if dsn == "" {
		dsn = pgTestDSNDefault
	}
	if !postgresReachable(t, dsn) {
		t.Skipf("postgres unreachable at %s (start deploy/postgres-compose.yml to run this leg)", dsn)
	}
	// Same-day DDL change (user_id → username): the shared test database
	// still carries the old table, and CREATE TABLE IF NOT EXISTS would
	// keep it — drop first so the migration rebuilds the new shape.
	raw, err := sql.Open(pgDriver, dsn)
	if err != nil {
		t.Fatalf("open raw pg: %v", err)
	}
	if _, err := raw.Exec(`DROP TABLE IF EXISTS user_devices CASCADE`); err != nil {
		t.Fatalf("drop stale device table: %v", err)
	}
	_ = raw.Close()
	pg, err := OpenDialect(DialectPostgres, dsn)
	if err != nil {
		t.Fatalf("OpenDialect(postgres): %v", err)
	}
	defer func() { _ = pg.Close() }()
	if _, err := pg.sql.Exec(`TRUNCATE TABLE user_devices CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	first, err := pg.UpsertDevice("usr_a", PlatformAndroid, "tok-1", EnvProduction, "1.0.0")
	if err != nil {
		t.Fatalf("pg register: %v", err)
	}
	moved, err := pg.UpsertDevice("usr_b", PlatformHarmony, "tok-1", EnvDevelopment, "2.0.0")
	if err != nil {
		t.Fatalf("pg rebind: %v", err)
	}
	if moved.ID != first.ID || moved.Username != "usr_b" {
		t.Fatalf("pg rebind must take the row over: %+v vs %+v", moved, first)
	}
	if err := pg.MarkDeviceInvalid("tok-1"); err != nil {
		t.Fatalf("pg mark invalid: %v", err)
	}
	revived, err := pg.UpsertDevice("usr_b", PlatformHarmony, "tok-1", EnvDevelopment, "2.1.0")
	if err != nil {
		t.Fatalf("pg revive: %v", err)
	}
	if revived.ID != first.ID || revived.Status != DeviceStatusActive {
		t.Fatalf("pg revive: %+v", revived)
	}
	got, err := pg.ListDevicesByUser("usr_b")
	if err != nil {
		t.Fatalf("pg list: %v", err)
	}
	if len(got) != 1 || got[0].AppVersion != "2.1.0" {
		t.Fatalf("pg list: %+v", got)
	}
	if err := pg.DeleteDevice("usr_b", first.ID); err != nil {
		t.Fatalf("pg delete: %v", err)
	}
	if err := pg.DeleteDevice("usr_b", first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pg double delete: %v", err)
	}
}

// PG 平价：收件人列表的 IN 可见集过滤过占位符改写（?→$n 连续编号），
// 行序与过滤语义和 sqlite 一致。
func TestPostgresRecipientDeliveries(t *testing.T) {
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
	if _, err := pg.sql.Exec(`TRUNCATE TABLE app_deliveries CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	base := time.Unix(1764900000, 0)
	mk := func(id, aud string) *AppDelivery {
		return &AppDelivery{ID: id, AppID: "demo", Provider: "fcm", Status: "delivered",
			Level: "error", AudienceID: aud, Category: "deploy", Source: "app:demo",
			EventID: "evt-" + id, CreatedAt: base, UpdatedAt: base}
	}
	batch := []*AppDelivery{mk("pg-a", "alice"), mk("pg-b", "squad-a"), mk("pg-c", "bob")}
	// Stagger stamps so the order assertion has a deterministic sample.
	batch[0].CreatedAt = base.Add(-2 * time.Hour)
	batch[0].UpdatedAt = batch[0].CreatedAt
	batch[1].CreatedAt = base.Add(-time.Hour)
	batch[1].UpdatedAt = batch[1].CreatedAt
	if err := pg.SaveAppDeliveries(batch); err != nil {
		t.Fatalf("seed: %v", err)
	}
	got, err := pg.ListDeliveriesForAudiences([]string{"alice", "squad-a"})
	if err != nil {
		t.Fatalf("pg list: %v", err)
	}
	if len(got) != 2 || got[0].ID != "pg-b" || got[1].ID != "pg-a" {
		t.Fatalf("pg list: %+v", got)
	}
}
