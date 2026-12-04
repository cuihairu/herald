package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/cuihairu/herald/core/auth"
)

// APP-M2-01 acceptance for the store face: CreateUser lands the users row
// with the given hash and registration status, the UNIQUE(username)
// authority maps to auth.ErrUsernameTaken, and UserStatus reads the status
// back (the approval flow's gate, M2-02).

func TestCreateUserRoundTrip(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	if err := db.CreateUser("alice@example.test", "$2$bcrypt-fixture", UserStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}
	status, ok, err := db.UserStatus("alice@example.test")
	if err != nil || !ok {
		t.Fatalf("status after create: ok=%v err=%v", ok, err)
	}
	if status != UserStatusActive {
		t.Fatalf("status: got %q, want active", status)
	}

	// The row carries the hash as given and a usr_ id (identity convention
	// shared with EnsureAdminUser).
	var hash, id string
	if err := db.queryRow(
		`SELECT password_hash, user_id FROM users WHERE username = ?`, "alice@example.test",
	).Scan(&hash, &id); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if hash != "$2$bcrypt-fixture" {
		t.Fatalf("hash: got %q", hash)
	}
	if !strings.HasPrefix(id, "usr_") || len(id) != len("usr_")+18 {
		t.Fatalf("user id format: %q", id)
	}
}

func TestCreateUserPendingStatus(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	if err := db.CreateUser("bob@example.test", "$2$bcrypt-fixture", UserStatusPending); err != nil {
		t.Fatalf("create: %v", err)
	}
	status, ok, _ := db.UserStatus("bob@example.test")
	if !ok || status != UserStatusPending {
		t.Fatalf("pending status: ok=%v status=%q", ok, status)
	}
}

func TestCreateUserDuplicateRefused(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	if err := db.CreateUser("carol@example.test", "$2$one", UserStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}
	err := db.CreateUser("carol@example.test", "$2$two", UserStatusActive)
	if !errors.Is(err, auth.ErrUsernameTaken) {
		t.Fatalf("duplicate: expected auth.ErrUsernameTaken, got %v", err)
	}
	// The original row is untouched.
	var hash string
	if err := db.queryRow(
		`SELECT password_hash FROM users WHERE username = ?`, "carol@example.test",
	).Scan(&hash); err != nil || hash != "$2$one" {
		t.Fatalf("original row clobbered: hash=%q err=%v", hash, err)
	}
}

func TestUserStatusMissing(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	_, ok, err := db.UserStatus("nobody@example.test")
	if err != nil {
		t.Fatalf("missing status: %v", err)
	}
	if ok {
		t.Fatal("missing user reported ok")
	}
}

func TestPendingUsersAndSetUserStatus(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	// Second-granularity created_at ties are broken by username; pin
	// distinct timestamps so the order assertion is deterministic.
	for i, name := range []string{"zed@example.test", "amy@example.test", "mid@example.test"} {
		if err := db.CreateUser(name, "$2$hash", UserStatusPending); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := db.exec(`UPDATE users SET created_at = ? WHERE username = ?`, int64(1700000000+i), name); err != nil {
			t.Fatalf("pin created_at %s: %v", name, err)
		}
	}
	if err := db.CreateUser("done@example.test", "$2$hash", UserStatusActive); err != nil {
		t.Fatalf("create active: %v", err)
	}

	pending, err := db.PendingUsers()
	if err != nil {
		t.Fatalf("pending: %v", err)
	}
	want := []string{"zed@example.test", "amy@example.test", "mid@example.test"}
	if len(pending) != len(want) {
		t.Fatalf("pending list: got %v, want %v", pending, want)
	}
	for i := range want {
		if pending[i] != want[i] {
			t.Fatalf("pending order: got %v, want %v", pending, want)
		}
	}

	// Approval drops the user from the queue.
	if err := db.SetUserStatus("amy@example.test", UserStatusActive); err != nil {
		t.Fatalf("approve: %v", err)
	}
	status, ok, _ := db.UserStatus("amy@example.test")
	if !ok || status != UserStatusActive {
		t.Fatalf("approved status: ok=%v status=%q", ok, status)
	}
	pending, _ = db.PendingUsers()
	for _, name := range pending {
		if name == "amy@example.test" {
			t.Fatalf("approved user still pending: %v", pending)
		}
	}

	// Unknown usernames are ErrNotFound, not a silent no-op.
	if err := db.SetUserStatus("ghost@example.test", UserStatusActive); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown user: expected ErrNotFound, got %v", err)
	}
}

func TestUserIDByUsername(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	if _, err := db.exec(
		`INSERT INTO users (user_id, username, password_hash, status, created_at) VALUES (?, ?, ?, ?, ?)`,
		"usr_u1", "u1@example.test", "$2$hash", UserStatusActive, int64(1700000000),
	); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	uid, ok, err := db.UserIDByUsername("u1@example.test")
	if err != nil || !ok || uid != "usr_u1" {
		t.Fatalf("resolve: uid=%q ok=%v err=%v", uid, ok, err)
	}
	_, ok, _ = db.UserIDByUsername("nobody@example.test")
	if ok {
		t.Fatal("unknown username resolved as found")
	}
}

func TestConsoleAppsForOwner(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()

	// Two owners; the FK-lax sqlite fallback tolerates the missing rows,
	// but create them anyway so the join shows owner usernames.
	for _, u := range []struct {
		id, name string
	}{
		{"usr_o1", "o1@example.test"},
		{"usr_o2", "o2@example.test"},
	} {
		if _, err := db.exec(
			`INSERT INTO users (user_id, username, password_hash, status, created_at) VALUES (?, ?, ?, ?, ?)`,
			u.id, u.name, "$2$hash", UserStatusActive, int64(1700000000),
		); err != nil {
			t.Fatalf("seed owner %s: %v", u.name, err)
		}
	}
	app1, err := db.CreateAppWithSecret("usr_o1", "One")
	if err != nil {
		t.Fatalf("create o1 app: %v", err)
	}
	app2, err := db.CreateAppWithSecret("usr_o2", "Two")
	if err != nil {
		t.Fatalf("create o2 app: %v", err)
	}

	o1, err := db.ConsoleAppsForOwner("usr_o1")
	if err != nil {
		t.Fatalf("owner list: %v", err)
	}
	if len(o1) != 1 || o1[0].AppID != app1.Info.AppID {
		t.Fatalf("owner list for o1: %+v", o1)
	}
	if o1[0].OwnerUsername != "o1@example.test" {
		t.Fatalf("owner username join: %q", o1[0].OwnerUsername)
	}

	all, err := db.ConsoleApps()
	if err != nil {
		t.Fatalf("full list: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("full list: %d apps, want 2", len(all))
	}
	_ = app2
}
