package store

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// APP-M1-03 acceptance for the appid/secret generators and the create path:
// format (prefix + exact length + alphabet), uniqueness across a wide fan
// of draws, and the persistence rule that only the sha256 hex hash of the
// secret reaches disk while the plaintext is handed back exactly once.

func tempStore(t *testing.T) *DB {
	t.Helper()
	db, err := Open(t.TempDir() + "/apps.db")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return db
}

func seedUser(t *testing.T, db *DB) string {
	t.Helper()
	if _, err := db.sql.Exec(
		`INSERT INTO users (user_id, username, password_hash, status, created_at) VALUES (?, ?, ?, ?, ?)`,
		"usr_test", "test@example.test", "bcrypt-fixture", "active", int64(1700000000),
	); err != nil {
		t.Fatalf("seed users row: %v", err)
	}
	return "usr_test"
}

func TestGenerateAppIDFormat(t *testing.T) {
	id, err := GenerateAppID()
	if err != nil {
		t.Fatalf("GenerateAppID: %v", err)
	}
	if !strings.HasPrefix(id, appIDPrefix) {
		t.Fatalf("appid %q must carry the %q prefix", id, appIDPrefix)
	}
	body := id[len(appIDPrefix):]
	if len(body) != appIDBodyLen {
		t.Fatalf("appid body is %d chars (%q), want %d", len(body), id, appIDBodyLen)
	}
	for _, c := range body {
		if !strings.ContainsRune(crockfordAlphabet, c) {
			t.Errorf("appid %q carries a non-crockford character %q", id, c)
		}
	}
	// The alphabet must stay free of the four ambiguous crockford letters,
	// otherwise a display-side typo becomes a different app.
	for _, bad := range []rune{'I', 'L', 'O', 'U'} {
		if strings.ContainsRune(crockfordAlphabet, bad) {
			t.Errorf("crockford alphabet must not contain %q", bad)
		}
	}
}

func TestGenerateAppSecretFormat(t *testing.T) {
	plain, err := GenerateAppSecret()
	if err != nil {
		t.Fatalf("GenerateAppSecret: %v", err)
	}
	if !strings.HasPrefix(plain, appSecretPrefix) {
		t.Fatalf("secret must carry the %q prefix", appSecretPrefix)
	}
	body := plain[len(appSecretPrefix):]
	// 32 bytes of raw base64url are 43 characters (no padding).
	if len(body) != 43 {
		t.Fatalf("secret body is %d chars, want 43 (%q)", len(body), plain)
	}
	for _, c := range body {
		alnum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !alnum && c != '-' && c != '_' {
			t.Errorf("secret body %q carries a non-base64url character %q", body, c)
		}
	}
}

func TestGeneratorsProduceUniqueValues(t *testing.T) {
	const draws = 2000
	ids := map[string]bool{}
	secrets := map[string]bool{}
	for i := 0; i < draws; i++ {
		id, err := GenerateAppID()
		if err != nil {
			t.Fatalf("GenerateAppID: %v", err)
		}
		ids[id] = true
		plain, err := GenerateAppSecret()
		if err != nil {
			t.Fatalf("GenerateAppSecret: %v", err)
		}
		secrets[plain] = true
	}
	if len(ids) != draws {
		t.Errorf("only %d distinct appids out of %d draws", len(ids), draws)
	}
	if len(secrets) != draws {
		t.Errorf("only %d distinct secrets out of %d draws", len(secrets), draws)
	}
}

func TestGenerateAppIDEntropyFailure(t *testing.T) {
	restore := randRead
	defer func() { randRead = restore }()
	randRead = func(b []byte) (int, error) { return 0, errors.New("entropy pool exhausted") }

	if _, err := GenerateAppID(); err == nil {
		t.Fatal("expected an error when the entropy source fails")
	}
}

func TestCreateAppWithSecretStoresHashOnly(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	owner := seedUser(t, db)

	created, err := db.CreateAppWithSecret(owner, "Fixture app")
	if err != nil {
		t.Fatalf("CreateAppWithSecret: %v", err)
	}

	// The plaintext is handed back exactly once, with the bearer prefix.
	if !strings.HasPrefix(created.Secret, appSecretPrefix) {
		t.Fatalf("returned secret %q lacks the bearer prefix", created.Secret)
	}
	if len(created.Secret) != len(appSecretPrefix)+43 {
		t.Fatalf("returned secret has %d chars, want %d", len(created.Secret), len(appSecretPrefix)+43)
	}

	// Only the hash may reach disk: scan every column of both tables for
	// the credential. The summary column legitimately holds the first 8
	// display characters (design §2.1), so the needles are the full
	// credential and its full body, neither of which is stored.
	needles := []string{created.Secret, created.Secret[len(appSecretPrefix):]}
	var found int
	for _, stmt := range []string{
		"SELECT app_id, owner_user_id, display_name, environment, status, created_at FROM apps",
		"SELECT id, app_id, secret_hash, summary, scopes, environment, status, created_at, revoked_at, last_used_at FROM app_secrets",
	} {
		rows, err := db.sql.Query(stmt)
		if err != nil {
			t.Fatalf("scan %q: %v", stmt, err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatalf("row scan: %v", err)
			}
			for _, v := range vals {
				s, ok := v.(string)
				if !ok {
					continue
				}
				for _, n := range needles {
					if strings.Contains(s, n) {
						found++
					}
				}
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows.Err: %v", err)
		}
		_ = rows.Close()
	}
	if found != 0 {
		t.Fatalf("plaintext material leaked into %d stored column value(s)", found)
	}

	// The row's hash must equal the sha256 of the exact returned string.
	wantHash := sha256Hex(created.Secret)
	var (
		storedHash, summary, scopes, status string
		secretAppID                         string
	)
	if err := db.sql.QueryRow(
		`SELECT secret_hash, summary, scopes, status, app_id FROM app_secrets WHERE app_id = ?`,
		created.Info.AppID,
	).Scan(&storedHash, &summary, &scopes, &status, &secretAppID); err != nil {
		t.Fatalf("read app_secrets: %v", err)
	}
	if storedHash != wantHash {
		t.Errorf("stored hash %s != sha256(plaintext) %s", storedHash, wantHash)
	}
	if summary != created.Secret[:8] {
		t.Errorf("summary %q != first 8 chars of the credential", summary)
	}
	if status != "active" {
		t.Errorf("secret status %q, want active", status)
	}
	var got []string
	if err := json.Unmarshal([]byte(scopes), &got); err != nil {
		t.Fatalf("scopes is not valid JSON: %v (%q)", err, scopes)
	}
	if !equalStrings(got, []string{"trigger", "query", "config"}) {
		t.Errorf("scopes %v, want the three seed values", got)
	}

	// The app row is readable through the public identifier.
	app, err := db.AppByAppID(created.Info.AppID)
	if err != nil {
		t.Fatalf("AppByAppID: %v", err)
	}
	if app.OwnerUserID != owner || app.DisplayName != "Fixture app" || app.Environment != "default" || app.Status != "enabled" {
		t.Errorf("app row wrong: %+v", app)
	}
}

func TestCreateAppWithSecretInputValidation(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	seedUser(t, db)

	if _, err := db.CreateAppWithSecret("", "Fixture"); err == nil {
		t.Error("expected an error for an empty owner user id")
	}
	if _, err := db.CreateAppWithSecret("usr_test", "   "); err == nil {
		t.Error("expected an error for an empty display name")
	}
}

// TestCreateAppWithSecretRetriesOnAppIDCollision drives the insert-retry
// branch: the first appid draw is pinned to an identifier that already
// exists, so the insert must collide and the second, real draw must win.
func TestCreateAppWithSecretRetriesOnAppIDCollision(t *testing.T) {
	db := tempStore(t)
	defer func() { _ = db.Close() }()
	owner := seedUser(t, db)

	taken := appIDPrefix + strings.Repeat("8", appIDBodyLen)
	if _, err := db.sql.Exec(
		`INSERT INTO apps (app_id, owner_user_id, display_name, created_at) VALUES (?, ?, ?, ?)`,
		taken, owner, "Taken", int64(1700000000),
	); err != nil {
		t.Fatalf("seed colliding app: %v", err)
	}

	restore := randRead
	draws := 0
	defer func() { randRead = restore }()
	randRead = func(b []byte) (int, error) {
		if len(b) != appIDBodyLen {
			return rand.Read(b) // secret draw and later appid draws stay real
		}
		draws++
		if draws == 1 {
			// 0x28 masked with 31 is 8, and alphabet[8] is '8'.
			for i := range b {
				b[i] = 0x28
			}
			return len(b), nil
		}
		return rand.Read(b)
	}

	created, err := db.CreateAppWithSecret(owner, "Fixture app")
	if err != nil {
		t.Fatalf("CreateAppWithSecret: %v", err)
	}
	if created.Info.AppID == taken {
		t.Fatalf("minted the already-taken appid %q", taken)
	}
	if draws != 2 {
		t.Errorf("expected 2 appid draws (collision then success), got %d", draws)
	}
	if _, err := db.AppByAppID(created.Info.AppID); err != nil {
		t.Errorf("retried app row not persisted: %v", err)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
