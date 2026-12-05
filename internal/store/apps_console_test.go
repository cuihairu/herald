package store

import (
	"errors"
	"testing"
)

// APP-M1-06 store-side coverage: the admin reuse check and the console
// list with its stat summary (counts come from directly inserted
// event/delivery rows, which is exactly what the §3 write face will
// produce later).

func TestEnsureAdminUserReusesAndRefuses(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	if err := db.SetPasswordHash("admin", "bcrypt-hash"); err != nil {
		t.Fatalf("seed admin credential: %v", err)
	}

	id1, err := db.EnsureAdminUser("admin")
	if err != nil {
		t.Fatalf("EnsureAdminUser: %v", err)
	}
	if len(id1) < 8 || id1[:4] != "usr_" {
		t.Errorf("user id %q lacks the usr_ prefix", id1)
	}
	// Second call for the same username resolves the same row.
	id2, err := db.EnsureAdminUser("admin")
	if err != nil {
		t.Fatalf("second EnsureAdminUser: %v", err)
	}
	if id1 != id2 {
		t.Errorf("ensure created a second user row: %s vs %s", id1, id2)
	}

	// Unknown dashboard credential: reuse check refuses.
	if _, err := db.EnsureAdminUser("ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown username: expected ErrNotFound, got %v", err)
	}
}

func TestConsoleAppsListWithStats(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	if err := db.SetPasswordHash("admin", "bcrypt-hash"); err != nil {
		t.Fatal(err)
	}
	owner, err := db.EnsureAdminUser("admin")
	if err != nil {
		t.Fatal(err)
	}

	first, err := db.CreateAppWithSecret(owner, "First")
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.CreateAppWithSecret(owner, "Second")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateAppSecret(first.Info.AppID); err != nil {
		t.Fatal(err)
	}

	// Lifetime traffic for the first app: one event, two deliveries.
	for _, fx := range []struct {
		stmt string
		args []any
	}{
		{`INSERT INTO app_events (id, app_id, kind, created_at) VALUES (?, ?, ?, ?)`,
			[]any{"evt_1", first.Info.AppID, "build.finished", int64(1700000100)}},
		{`INSERT INTO app_deliveries (id, app_id, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			[]any{"dlv_1", first.Info.AppID, "success", int64(1700000200), int64(1700000200)}},
		{`INSERT INTO app_deliveries (id, app_id, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			[]any{"dlv_2", first.Info.AppID, "failed", int64(1700000300), int64(1700000300)}},
	} {
		if _, err := db.sql.Exec(fx.stmt, fx.args...); err != nil {
			t.Fatalf("fixture insert: %v", err)
		}
	}

	apps, err := db.ConsoleApps()
	if err != nil {
		t.Fatalf("ConsoleApps: %v", err)
	}
	if len(apps) != 2 {
		t.Fatalf("expected 2 apps, got %d", len(apps))
	}
	// Newest first: both creations may land in the same unix second, so
	// pin the timestamps before asserting the order.
	if _, err := db.sql.Exec(`UPDATE apps SET created_at = 1699999999 WHERE app_id = ?`, first.Info.AppID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`UPDATE apps SET created_at = 1700000000 WHERE app_id = ?`, second.Info.AppID); err != nil {
		t.Fatal(err)
	}
	if apps, err = db.ConsoleApps(); err != nil {
		t.Fatal(err)
	}
	if apps[0].AppID != second.Info.AppID {
		t.Errorf("list order wrong: first row is %s, want the newest %s", apps[0].AppID, second.Info.AppID)
	}
	byID := map[string]*ConsoleApp{}
	for _, a := range apps {
		byID[a.AppID] = a
	}
	f := byID[first.Info.AppID]
	if f == nil || f.OwnerUsername != "admin" || f.DisplayName != "First" || f.Status != "enabled" {
		t.Fatalf("first app view wrong: %+v", f)
	}
	if f.ActiveSecrets != 2 || f.Events != 1 || f.Deliveries != 2 {
		t.Errorf("first app stats wrong: secrets=%d events=%d deliveries=%d, want 2/1/2",
			f.ActiveSecrets, f.Events, f.Deliveries)
	}
	s := byID[second.Info.AppID]
	if s == nil || s.ActiveSecrets != 1 || s.Events != 0 || s.Deliveries != 0 {
		t.Errorf("second app stats wrong: %+v", s)
	}
}
