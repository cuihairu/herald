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
