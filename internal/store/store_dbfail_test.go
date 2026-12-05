package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/core/deliverystore"
)

// Storage-fault coverage (CI gate: 100% statements). Every store read or
// write funnels through database/sql, so a scripted driver can fail any
// operation at an exact position: open transaction, exec, query, row
// iteration or commit. Those are the fault arms a real sqlite connection
// cannot produce on demand (unique-violations are the one storage error a
// real handle does produce, and the table tests pin the message-based
// detection with the exact text modernc sqlite reports).

// scriptedStep is one scripted database operation.
type scriptedStep struct {
	err         error            // fail the operation with this error
	rows        [][]driver.Value // successful query result (empty slice = sql.ErrNoRows)
	rowsNextErr error            // error surfaced by rows.Err() after the scripted rows
	resultRows  int64            // RowsAffected of a successful exec
	resultErr   error            // fail the result's RowsAffected report
}

func stepFail(err error) scriptedStep { return scriptedStep{err: err} }
func stepRows(r ...[]driver.Value) scriptedStep {
	return scriptedStep{rows: r}
}

// stepResultErr scripts a successful exec whose RowsAffected report
// itself fails — the arm the bounded cleanup loop surfaces per table.
func stepResultErr(err error) scriptedStep { return scriptedStep{resultErr: err} }

// stepRowsNextErr scripts a query that yields one valid row and then an
// iteration error — the arm rows.Err() reports after the loop breaks.
func stepRowsNextErr(row []driver.Value, nextErr error) scriptedStep {
	return scriptedStep{rows: [][]driver.Value{row}, rowsNextErr: nextErr}
}

// uniqueErr builds the exact text modernc sqlite reports for a
// uniqueness clash, which isUniqueViolation matches on the message.
func uniqueErr(tableCol string) error {
	return errors.New("UNIQUE constraint failed: " + tableCol)
}

// pgFail mirrors the pgx duplicate-key text the other arm of
// isUniqueViolation recognises.
func pgFail() error {
	return errors.New("ERROR: duplicate key value violates unique constraint \"users_pkey\" (SQLSTATE 23505)")
}

// scriptedConn serves one connection that pops the next scripted step on
// every Begin/Exec/Query. Running past the script is a test bug and fails
// loudly instead of silently succeeding.
type scriptedConn struct {
	steps   []scriptedStep
	queries []string // every SQL handed to Prepare, in order
	exhaust int      // number of operations past the script
}

func (c *scriptedConn) pop() (scriptedStep, error) {
	if len(c.steps) == 0 {
		c.exhaust++
		return scriptedStep{}, errors.New("dbfail test: script exhausted")
	}
	s := c.steps[0]
	c.steps = c.steps[1:]
	return s, nil
}

func (c *scriptedConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *scriptedConn) Driver() driver.Driver                        { return nil }

func (c *scriptedConn) Prepare(query string) (driver.Stmt, error) {
	c.queries = append(c.queries, query)
	return &scriptedStmt{c: c}, nil
}
func (c *scriptedConn) Close() error { return nil }
func (c *scriptedConn) Begin() (driver.Tx, error) {
	s, err := c.pop()
	if err != nil {
		return nil, err
	}
	if s.err != nil {
		return nil, s.err
	}
	return &scriptedTx{c: c}, nil
}

type scriptedStmt struct {
	c *scriptedConn
}

func (s *scriptedStmt) Close() error  { return nil }
func (s *scriptedStmt) NumInput() int { return -1 }

func (s *scriptedStmt) Exec([]driver.Value) (driver.Result, error) {
	step, err := s.c.pop()
	if err != nil {
		return nil, err
	}
	if step.err != nil {
		return nil, step.err
	}
	if step.resultErr != nil {
		return failingResult{err: step.resultErr}, nil
	}
	return driver.RowsAffected(step.resultRows), nil
}

// failingResult is a successful exec whose row-count report fails.
type failingResult struct{ err error }

func (r failingResult) LastInsertId() (int64, error) { return 0, r.err }
func (r failingResult) RowsAffected() (int64, error) { return 0, r.err }

func (s *scriptedStmt) Query([]driver.Value) (driver.Rows, error) {
	step, err := s.c.pop()
	if err != nil {
		return nil, err
	}
	if step.err != nil {
		return nil, step.err
	}
	return &scriptedRows{cols: step.rows, nextErr: step.rowsNextErr}, nil
}

type scriptedTx struct {
	c *scriptedConn
}

func (t *scriptedTx) Commit() error {
	step, err := t.c.pop()
	if err != nil {
		return err
	}
	return step.err
}
func (t *scriptedTx) Rollback() error { return nil }

type scriptedRows struct {
	cols    [][]driver.Value
	nextErr error
	pos     int
}

// Columns reports the width of the scripted row so database/sql's
// destination-argument check mirrors the real driver contract before Scan.
func (r *scriptedRows) Columns() []string {
	n := 1
	if len(r.cols) > 0 {
		n = len(r.cols[0])
	}
	names := make([]string, n)
	for i := range names {
		names[i] = "c" + strconv.Itoa(i)
	}
	return names
}
func (r *scriptedRows) Close() error { return nil }
func (r *scriptedRows) Next(dest []driver.Value) error {
	if r.pos < len(r.cols) {
		row := r.cols[r.pos]
		r.pos++
		copy(dest, row)
		return nil
	}
	if r.nextErr != nil {
		return r.nextErr
	}
	return io.EOF
}

// scriptDB opens a DB handle over the scripted connection. The dialect is
// explicit: the postgres variant proves the query rewrite runs over the
// same code path. The handle is closed at cleanup so an open sqlite-style
// pooling handle never leaks past the test.
func scriptDB(t *testing.T, dialect Dialect, steps ...scriptedStep) (*DB, *scriptedConn) {
	t.Helper()
	c := &scriptedConn{steps: steps}
	db := &DB{sql: sql.OpenDB(c), dialect: dialect}
	t.Cleanup(func() { _ = db.Close() })
	return db, c
}

// --- helpers for scripted rows -------------------------------------------------

func row1(v driver.Value) []driver.Value { return []driver.Value{v} }
func nil8() []driver.Value               { return make([]driver.Value, 8) }
func validSecretRow() []driver.Value {
	return []driver.Value{"sec_1", "her_app0000000000", "abcd1234",
		`["trigger","query","config"]`, "active", int64(1700000000), nil, nil}
}
func validRuntimeSecretRow(appID, scopes string) []driver.Value {
	return []driver.Value{appID, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", scopes}
}

// --- store.go: dialect rewrite and unique-violation detection -------------------

func TestQueryRewritesPostgresPlaceholders(t *testing.T) {
	pg := &DB{dialect: DialectPostgres}
	got := pg.q(`SELECT hash FROM api_keys WHERE name = ? AND prefix = ?`)
	want := `SELECT hash FROM api_keys WHERE name = $1 AND prefix = $2`
	if got != want {
		t.Fatalf("postgres rewrite: got %q, want %q", got, want)
	}
	// A query without placeholders passes through the builder untouched.
	if plain := pg.q("SELECT 1"); plain != "SELECT 1" {
		t.Fatalf("placeholder-free rewrite: %q", plain)
	}
	// The sqlite dialect must never rewrite (positional ? stays).
	if sq := (&DB{dialect: DialectSQLite}).q("a = ? AND b = ?"); sq != "a = ? AND b = ?" {
		t.Fatalf("sqlite passthrough broken: %q", sq)
	}
}

func TestIsUniqueViolationDialects(t *testing.T) {
	if isUniqueViolation(nil) {
		t.Fatal("nil error must not read as a unique violation")
	}
	if !isUniqueViolation(uniqueErr("apps.app_id")) {
		t.Fatal("modernc sqlite text not recognised")
	}
	if !isUniqueViolation(pgFail()) {
		t.Fatal("pgx text not recognised")
	}
	if isUniqueViolation(errors.New("database is locked")) {
		t.Fatal("unrelated storage error misread as unique violation")
	}
}

// --- apps.go: the create path under storage faults ------------------------------

func TestGenerateAppSecretEntropyFailure(t *testing.T) {
	restore := randRead
	defer func() { randRead = restore }()
	randRead = func(b []byte) (int, error) { return 0, errors.New("entropy pool exhausted") }
	if _, err := GenerateAppSecret(); err == nil {
		t.Fatal("expected an error when the entropy source fails")
	}
}

func TestCreateAppWithSecretStorageFailures(t *testing.T) {
	t.Run("secret entropy draw fails", func(t *testing.T) {
		restore := randRead
		defer func() { randRead = restore }()
		randRead = func(b []byte) (int, error) { return 0, errors.New("entropy pool exhausted") }
		db, _ := scriptDB(t, DialectSQLite)
		if _, err := db.CreateAppWithSecret("usr_test", "Name"); err == nil {
			t.Fatal("expected the secret entropy failure to abort the create")
		}
	})
	t.Run("appid entropy draw fails after the secret", func(t *testing.T) {
		restore := randRead
		defer func() { randRead = restore }()
		calls := 0
		randRead = func(b []byte) (int, error) {
			calls++
			if calls == 2 {
				return 0, errors.New("entropy pool exhausted")
			}
			return len(b), nil
		}
		db, _ := scriptDB(t, DialectSQLite)
		if _, err := db.CreateAppWithSecret("usr_test", "Name"); err == nil {
			t.Fatal("expected the appid entropy failure to abort the create")
		}
	})
	t.Run("begin fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("pool drained")))
		if _, err := db.CreateAppWithSecret("usr_test", "Name"); err == nil || !strings.Contains(err.Error(), "begin") {
			t.Fatalf("expected a begin error, got %v", err)
		}
	})
	t.Run("app insert fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, scriptedStep{}, stepFail(errors.New("disk on fire")))
		_, err := db.CreateAppWithSecret("usr_test", "Name")
		if err == nil || strings.Contains(err.Error(), "insert secret") || strings.Contains(err.Error(), "begin") {
			t.Fatalf("expected the app-insert error, got %v", err)
		}
	})
	t.Run("appid collision retries then gives up", func(t *testing.T) {
		steps := make([]scriptedStep, 0, 2*appIDAttempts)
		for range appIDAttempts {
			steps = append(steps, scriptedStep{}, stepFail(uniqueErr("apps.app_id")))
		}
		db, _ := scriptDB(t, DialectSQLite, steps...)
		_, err := db.CreateAppWithSecret("usr_test", "Name")
		if err == nil || !strings.Contains(err.Error(), "no unique appid after 5 attempts") {
			t.Fatalf("expected the retry exhaustion error, got %v", err)
		}
	})
	t.Run("secret insert fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			scriptedStep{}, scriptedStep{}, stepFail(errors.New("disk on fire")))
		if _, err := db.CreateAppWithSecret("usr_test", "Name"); err == nil || !strings.Contains(err.Error(), "insert secret") {
			t.Fatalf("expected the secret-insert error, got %v", err)
		}
	})
	t.Run("secret insert unique violation is an entropy alarm", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			scriptedStep{}, scriptedStep{}, stepFail(uniqueErr("app_secrets.secret_hash")))
		_, err := db.CreateAppWithSecret("usr_test", "Name")
		if err == nil || !strings.Contains(err.Error(), "entropy source is suspect") {
			t.Fatalf("expected the duplicate-hash alarm, got %v", err)
		}
	})
	t.Run("commit fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			scriptedStep{}, scriptedStep{}, scriptedStep{}, stepFail(errors.New("commit lost")))
		if _, err := db.CreateAppWithSecret("usr_test", "Name"); err == nil || !strings.Contains(err.Error(), "commit") {
			t.Fatalf("expected a commit error, got %v", err)
		}
	})
}

func TestAppByAppIDStorageFailure(t *testing.T) {
	t.Run("storage failure is a generic error", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("connection reset")))
		if _, err := db.AppByAppID("her_x"); err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("expected a generic load error, got %v", err)
		}
	})
	t.Run("unknown app answers ErrNotFound", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepRows())
		if _, err := db.AppByAppID("her_missing000000"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
	})
}

func TestSetAppStatusStorageFailure(t *testing.T) {
	db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("disk on fire")))
	if err := db.DisableApp("her_x"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("expected a generic status error, got %v", err)
	}
	if err := db.EnableApp("her_x"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("expected a generic status error, got %v", err)
	}
}

// --- apps_secrets.go: mint, verify, revoke, list under storage faults -----------

func TestCreateAppSecretStorageFailures(t *testing.T) {
	t.Run("mint entropy draw fails", func(t *testing.T) {
		restore := randRead
		defer func() { randRead = restore }()
		randRead = func(b []byte) (int, error) { return 0, errors.New("entropy pool exhausted") }
		db, _ := scriptDB(t, DialectSQLite)
		if _, err := db.CreateAppSecret("her_app0000000000"); err == nil {
			t.Fatal("expected the entropy failure to abort the mint")
		}
	})
	t.Run("begin fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("pool drained")))
		if _, err := db.CreateAppSecret("her_x"); err == nil || !strings.Contains(err.Error(), "begin") {
			t.Fatalf("expected a begin error, got %v", err)
		}
	})
	t.Run("postgres adds the row lock to the exists check", func(t *testing.T) {
		db, c := scriptDB(t, DialectPostgres,
			scriptedStep{},           // begin
			stepRows(row1(int64(1))), // apps row exists
			stepRows(row1(int64(0))), // active count 0
			scriptedStep{},           // insert
			scriptedStep{},           // commit
		)
		created, err := db.CreateAppSecret("her_app0000000000")
		if err != nil || created == nil {
			t.Fatalf("mint on the stub failed: %v", err)
		}
		if !strings.Contains(c.queries[0], "FOR UPDATE") {
			t.Fatalf("postgres exists check lost the row lock: %q", c.queries[0])
		}
		if strings.Contains(c.queries[1], "FOR UPDATE") {
			t.Fatalf("count query must not carry the lock hint: %q", c.queries[1])
		}
	})
	t.Run("exists check fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, scriptedStep{}, stepFail(errors.New("connection reset")))
		if _, err := db.CreateAppSecret("her_x"); err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("expected a generic mint error, got %v", err)
		}
	})
	t.Run("active count fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			scriptedStep{}, stepRows(row1(int64(1))), stepFail(errors.New("connection reset")))
		if _, err := db.CreateAppSecret("her_x"); err == nil || errors.Is(err, ErrSecretLimit) {
			t.Fatalf("expected a generic count error, got %v", err)
		}
	})
	t.Run("insert unique violation is an entropy alarm", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			scriptedStep{}, stepRows(row1(int64(1))), stepRows(row1(int64(0))),
			stepFail(uniqueErr("app_secrets.id")))
		_, err := db.CreateAppSecret("her_x")
		if err == nil || !strings.Contains(err.Error(), "entropy source is suspect") {
			t.Fatalf("expected the duplicate-hash alarm, got %v", err)
		}
	})
	t.Run("insert fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			scriptedStep{}, stepRows(row1(int64(1))), stepRows(row1(int64(0))),
			stepFail(errors.New("disk on fire")))
		if _, err := db.CreateAppSecret("her_x"); err == nil {
			t.Fatal("expected a generic mint error")
		}
	})
	t.Run("commit fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			scriptedStep{}, stepRows(row1(int64(1))), stepRows(row1(int64(0))),
			scriptedStep{}, stepFail(errors.New("commit lost")))
		if _, err := db.CreateAppSecret("her_x"); err == nil || !strings.Contains(err.Error(), "commit") {
			t.Fatalf("expected a commit error, got %v", err)
		}
	})
}

func TestVerifyAppSecretStorageFailures(t *testing.T) {
	t.Run("lookup fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("connection reset")))
		ok, err := db.VerifyAppSecret("her_x", "her_sk_y")
		if ok || err == nil {
			t.Fatalf("verify must fail closed: ok=%v err=%v", ok, err)
		}
	})
	t.Run("last-used touch fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepRows(row1(int64(1))), stepFail(errors.New("disk on fire")))
		ok, err := db.VerifyAppSecret("her_x", "her_sk_y")
		if ok || err == nil {
			t.Fatalf("a failed touch must fail the verification: ok=%v err=%v", ok, err)
		}
	})
}

func TestRevokeAppSecretStorageFailure(t *testing.T) {
	db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("disk on fire")))
	if err := db.RevokeAppSecret("her_x", "sec_1"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("expected a generic revoke error, got %v", err)
	}
}

func TestListAppSecretsStorageFailures(t *testing.T) {
	t.Run("query fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("connection reset")))
		if _, err := db.ListAppSecrets("her_x"); err == nil {
			t.Fatal("expected a list error")
		}
	})
	t.Run("row scan fails on NULL columns", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepRows(nil8()))
		if _, err := db.ListAppSecrets("her_x"); err == nil || !strings.Contains(err.Error(), "scan") {
			t.Fatalf("expected a scan error, got %v", err)
		}
	})
	t.Run("corrupt scopes json fails", func(t *testing.T) {
		bad := []driver.Value{"sec_1", "her_app0000000000", "abcd1234", "{not-json", "active", int64(1), nil, nil}
		db, _ := scriptDB(t, DialectSQLite, stepRows(bad))
		if _, err := db.ListAppSecrets("her_x"); err == nil || !strings.Contains(err.Error(), "scopes") {
			t.Fatalf("expected a scopes error, got %v", err)
		}
	})
	t.Run("iteration error surfaces through rows.Err", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRowsNextErr(validSecretRow(), errors.New("connection lost mid-scan")))
		if _, err := db.ListAppSecrets("her_x"); err == nil {
			t.Fatal("expected the iteration error to surface through rows.Err")
		}
	})
}

// --- users.go: registration statuses under storage faults ------------------------

func TestCreateUserStorageFailures(t *testing.T) {
	t.Run("entropy draw fails", func(t *testing.T) {
		restore := randRead
		defer func() { randRead = restore }()
		randRead = func(b []byte) (int, error) { return 0, errors.New("entropy pool exhausted") }
		db, _ := scriptDB(t, DialectSQLite)
		if err := db.CreateUser("alice@example.test", "$2$h", UserStatusActive); err == nil {
			t.Fatal("expected the entropy failure to abort the create")
		}
	})
	t.Run("insert fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("disk on fire")))
		err := db.CreateUser("alice@example.test", "$2$h", UserStatusActive)
		if err == nil || errors.Is(err, auth.ErrUsernameTaken) {
			t.Fatalf("expected a generic insert error, got %v", err)
		}
	})
}

func TestUserStatusStorageFailure(t *testing.T) {
	db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("connection reset")))
	_, ok, err := db.UserStatus("alice@example.test")
	if ok || err == nil {
		t.Fatalf("expected ok=false with an error, got ok=%v err=%v", ok, err)
	}
}

func TestPendingUsersStorageFailures(t *testing.T) {
	t.Run("query fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("connection reset")))
		if _, err := db.PendingUsers(); err == nil {
			t.Fatal("expected a query error")
		}
	})
	t.Run("row scan fails on NULL username", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepRows(row1(nil)))
		if _, err := db.PendingUsers(); err == nil || !strings.Contains(err.Error(), "scan") {
			t.Fatalf("expected a scan error, got %v", err)
		}
	})
	t.Run("iteration error surfaces through rows.Err", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepRowsNextErr(row1("amy@example.test"), errors.New("lost")))
		if _, err := db.PendingUsers(); err == nil {
			t.Fatal("expected the iteration error to surface")
		}
	})
}

func TestSetUserStatusStorageFailure(t *testing.T) {
	db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("disk on fire")))
	if err := db.SetUserStatus("alice@example.test", UserStatusActive); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("expected a generic status error, got %v", err)
	}
}

func TestUserIDByUsernameStorageFailure(t *testing.T) {
	db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("connection reset")))
	_, ok, err := db.UserIDByUsername("alice@example.test")
	if ok || err == nil {
		t.Fatalf("expected ok=false with an error, got ok=%v err=%v", ok, err)
	}
}

// --- apps_console.go: the admin reuse check and the console list -----------------

func hashRow() scriptedStep { return stepRows(row1("$2$bcrypt-hash")) }

func TestEnsureAdminUserStorageFailures(t *testing.T) {
	t.Run("credential lookup fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("connection reset")))
		if _, err := db.EnsureAdminUser("admin"); err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("expected a generic ensure error, got %v", err)
		}
	})
	t.Run("users lookup fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, hashRow(), stepFail(errors.New("connection reset")))
		if _, err := db.EnsureAdminUser("admin"); err == nil {
			t.Fatal("expected a generic ensure error")
		}
	})
	t.Run("identity entropy draw fails", func(t *testing.T) {
		restore := randRead
		defer func() { randRead = restore }()
		randRead = func(b []byte) (int, error) { return 0, errors.New("entropy pool exhausted") }
		db, _ := scriptDB(t, DialectSQLite, hashRow(), stepRows())
		if _, err := db.EnsureAdminUser("admin"); err == nil {
			t.Fatal("expected the entropy failure to abort the ensure")
		}
	})
	t.Run("insert fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, hashRow(), stepRows(), stepFail(errors.New("disk on fire")))
		if _, err := db.EnsureAdminUser("admin"); err == nil || !strings.Contains(err.Error(), "ensure admin user") {
			t.Fatalf("expected the insert error, got %v", err)
		}
	})
	t.Run("lost insert race resolves the winner", func(t *testing.T) {
		// Another ensure won UNIQUE(username); the loser must answer with
		// the id of the row the winner wrote, not its own error.
		db, _ := scriptDB(t, DialectSQLite,
			hashRow(), stepRows(), stepFail(uniqueErr("users.username")), stepRows(row1("usr_winner")))
		id, err := db.EnsureAdminUser("admin")
		if err != nil || id != "usr_winner" {
			t.Fatalf("expected the winner id, got id=%q err=%v", id, err)
		}
	})
	t.Run("lost insert race whose re-read also fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			hashRow(), stepRows(), stepFail(uniqueErr("users.username")), stepFail(errors.New("connection reset")))
		if _, err := db.EnsureAdminUser("admin"); err == nil {
			t.Fatal("expected the ensure to fail when the winner re-read fails")
		}
	})
	t.Run("postgres duplicate text reads as a lost race", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			hashRow(), stepRows(), stepFail(pgFail()), stepRows(row1("usr_pg")))
		id, err := db.EnsureAdminUser("admin")
		if err != nil || id != "usr_pg" {
			t.Fatalf("pgx duplicate text must read as a lost race: id=%q err=%v", id, err)
		}
	})
}

func TestConsoleAppsStorageFailures(t *testing.T) {
	t.Run("query fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("connection reset")))
		if _, err := db.ConsoleApps(); err == nil {
			t.Fatal("expected a query error")
		}
		if _, err := db.ConsoleAppsForOwner("usr_x"); err == nil {
			t.Fatal("expected a query error")
		}
	})
	t.Run("row scan fails on NULL columns", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepRows(make([]driver.Value, 9)))
		if _, err := db.ConsoleApps(); err == nil || !strings.Contains(err.Error(), "scan") {
			t.Fatalf("expected a scan error, got %v", err)
		}
	})
	t.Run("iteration error surfaces through rows.Err", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRowsNextErr([]driver.Value{"her_a", "admin", "Name", "default", "enabled",
				int64(1700000000), int64(1), int64(0), int64(0)}, errors.New("lost")))
		if _, err := db.ConsoleApps(); err == nil {
			t.Fatal("expected the iteration error to surface")
		}
	})
}

// --- apps_runtime.go: the registry feed under storage faults ----------------------

func TestRuntimeAppsStorageFailures(t *testing.T) {
	t.Run("apps query fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("connection reset")))
		if _, err := db.RuntimeApps(); err == nil {
			t.Fatal("expected a query error")
		}
	})
	t.Run("apps row scan fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepRows([]driver.Value{nil, nil}))
		if _, err := db.RuntimeApps(); err == nil || !strings.Contains(err.Error(), "scan") {
			t.Fatalf("expected a scan error, got %v", err)
		}
	})
	t.Run("apps iteration error", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRowsNextErr([]driver.Value{"her_app0000000000", "enabled"}, errors.New("lost")))
		if _, err := db.RuntimeApps(); err == nil {
			t.Fatal("expected the iteration error to surface")
		}
	})
	t.Run("secrets query fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRows([]driver.Value{"her_app0000000000", "enabled"}), stepFail(errors.New("connection reset")))
		if _, err := db.RuntimeApps(); err == nil || !strings.Contains(err.Error(), "secrets") {
			t.Fatalf("expected a secrets query error, got %v", err)
		}
	})
	t.Run("secrets row scan fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRows([]driver.Value{"her_app0000000000", "enabled"}), stepRows(make([]driver.Value, 3)))
		if _, err := db.RuntimeApps(); err == nil || !strings.Contains(err.Error(), "scan secret") {
			t.Fatalf("expected a secret scan error, got %v", err)
		}
	})
	t.Run("orphan secret row is corruption", func(t *testing.T) {
		// The sqlite fallback does not enforce the FK, so a secret whose app
		// row vanished must surface as an error, not a silently dropped key.
		db, _ := scriptDB(t, DialectSQLite,
			stepRows(), // no apps at all
			stepRows(validRuntimeSecretRow("her_ghost000000000", `["trigger"]`)))
		_, err := db.RuntimeApps()
		if err == nil || !strings.Contains(err.Error(), "references unknown app") {
			t.Fatalf("expected the orphan-secret error, got %v", err)
		}
	})
	t.Run("corrupt scopes json fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRows([]driver.Value{"her_app0000000000", "enabled"}),
			stepRows(validRuntimeSecretRow("her_app0000000000", "{not-json")))
		if _, err := db.RuntimeApps(); err == nil || !strings.Contains(err.Error(), "scopes") {
			t.Fatalf("expected a scopes error, got %v", err)
		}
	})
	t.Run("secrets iteration error", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRows([]driver.Value{"her_app0000000000", "enabled"}),
			stepRowsNextErr(validRuntimeSecretRow("her_app0000000000", `["trigger"]`), errors.New("lost")))
		if _, err := db.RuntimeApps(); err == nil {
			t.Fatal("expected the iteration error to surface")
		}
	})
}

func TestRuntimeAppByIDStorageFailures(t *testing.T) {
	t.Run("status lookup fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("connection reset")))
		if _, err := db.RuntimeAppByID("her_x"); err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("expected a generic load error, got %v", err)
		}
	})
	t.Run("secrets query fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRows(row1("enabled")), stepFail(errors.New("connection reset")))
		if _, err := db.RuntimeAppByID("her_x"); err == nil || !strings.Contains(err.Error(), "secrets") {
			t.Fatalf("expected a secrets query error, got %v", err)
		}
	})
	t.Run("secrets row scan fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRows(row1("enabled")), stepRows(make([]driver.Value, 2)))
		if _, err := db.RuntimeAppByID("her_x"); err == nil || !strings.Contains(err.Error(), "scan secret") {
			t.Fatalf("expected a secret scan error, got %v", err)
		}
	})
	t.Run("corrupt scopes json fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRows(row1("enabled")),
			stepRows([]driver.Value{"abc", "{not-json"}))
		if _, err := db.RuntimeAppByID("her_x"); err == nil || !strings.Contains(err.Error(), "scopes") {
			t.Fatalf("expected a scopes error, got %v", err)
		}
	})
	t.Run("secrets iteration error", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRows(row1("enabled")),
			stepRowsNextErr([]driver.Value{"abc", `["trigger"]`}, errors.New("lost")))
		if _, err := db.RuntimeAppByID("her_x"); err == nil {
			t.Fatal("expected the iteration error to surface")
		}
	})
	t.Run("disabled app loads flagged", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite,
			stepRows(row1("disabled")), stepRows())
		row, err := db.RuntimeAppByID("her_x")
		if err != nil || !row.Disabled || len(row.Secrets) != 0 {
			t.Fatalf("expected an empty disabled row, got %+v err=%v", row, err)
		}
	})
}

// --- deliveries.go: the app-history upsert under storage faults -------------------

func TestSaveAppDeliveriesStorageFailures(t *testing.T) {
	snap := &AppDelivery{ID: "d-1", AppID: "her_app0000000000", Provider: "webhook",
		Status: "delivered", CreatedAt: time.Unix(1700000000, 0), UpdatedAt: time.Unix(1700000000, 0)}
	t.Run("empty batch is a no-op", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite)
		if err := db.SaveAppDeliveries(nil); err != nil {
			t.Fatalf("empty batch: %v", err)
		}
	})
	t.Run("upsert fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, scriptedStep{}, stepFail(errors.New("disk on fire")))
		if err := db.SaveAppDeliveries([]*AppDelivery{snap}); err == nil {
			t.Fatal("expected the upsert error")
		}
	})
	t.Run("commit fails", func(t *testing.T) {
		db, _ := scriptDB(t, DialectSQLite, scriptedStep{}, scriptedStep{}, stepFail(errors.New("commit lost")))
		if err := db.SaveAppDeliveries([]*AppDelivery{snap}); err == nil || !strings.Contains(err.Error(), "commit") {
			t.Fatalf("expected a commit error, got %v", err)
		}
	})
}

func TestAppDeliveryByIDStorageFailure(t *testing.T) {
	db, _ := scriptDB(t, DialectSQLite, stepFail(errors.New("connection reset")))
	if _, err := db.AppDeliveryByID("d-1"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("expected a generic read error, got %v", err)
	}
}

// --- dialect.go / migrations.go: open and migrate arms behind seams ---------

func TestOpenDialectPostgresSucceedsBehindSeams(t *testing.T) {
	// The postgres open path runs migrations through two seams: the
	// connector (so a sqlite handle can stand in for the pgx pool) and the
	// migrate executor (so no server is needed). What is under test is the
	// wiring: pool cap, dialect flag, closer-ordering input.
	connRestore := pgConnector
	migrateRestore := migrateFunc
	defer func() {
		pgConnector = connRestore
		migrateFunc = migrateRestore
	}()
	pgConnector = func(dsn string) (*sql.DB, error) {
		return sql.Open(sqliteDriver, filepath.Join(t.TempDir(), "pg-standin.db"))
	}
	migrateFunc = func(Dialect, executor) error { return nil }

	db, err := OpenDialect(DialectPostgres, "postgres://standin")
	if err != nil {
		t.Fatalf("OpenDialect postgres behind seams: %v", err)
	}
	defer func() { _ = db.Close() }()
	if db.dialect != DialectPostgres {
		t.Fatalf("dialect = %q, want postgres", db.dialect)
	}
}

func TestScriptForRefusesUnknownDialect(t *testing.T) {
	if _, err := scriptFor(Dialect("oracle")); err == nil {
		t.Fatal("an unknown dialect must not resolve to a script")
	}
}

type failingExecutor struct{}

func (failingExecutor) Exec(string, ...any) (sql.Result, error) {
	return nil, errors.New("database is read-only")
}

func TestRunMigrationsSurfacesExecutorFailure(t *testing.T) {
	if err := runMigrations(DialectSQLite, failingExecutor{}); err == nil ||
		!strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected the executor failure to surface, got %v", err)
	}
	// An unknown dialect refuses before any statement runs — the same
	// arm OpenDialect's own switch guards from the other side.
	if err := runMigrations(Dialect("oracle"), failingExecutor{}); err == nil {
		t.Fatal("an unknown dialect must not resolve to a script")
	}
}

// --- persist.go: writer lifecycle arms ----------------------------------------

func TestDeliveryPersisterStartIsIdempotent(t *testing.T) {
	db, _ := scriptDB(t, DialectSQLite)
	p := NewDeliveryPersister(db, 0)
	p.Start()
	p.Start() // the second launch must be a no-op, not a second writer
	if err := p.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestDeliveryPersisterDrainsInBatches(t *testing.T) {
	db := newPersistDB(t)
	p := NewDeliveryPersister(db, 256)
	// A custom batch size would need the constructor knob; the default 64
	// plus 70 queued snapshots forces the drain loop to flush mid-drain.
	p.Start()
	for i := range 70 {
		d := deliverystore.NewDelivery(&core.DeliveryTask{
			ID: fmt.Sprintf("drain-%03d", i), Provider: "webhook", Source: "app:her_d",
			CreatedAt: time.Unix(1700000000, 0),
		})
		d.Status = string(core.StatusDelivered)
		p.Enqueue(d)
	}
	if err := p.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if p.Dropped() != 0 || p.Failed() != 0 {
		t.Fatalf("dropped=%d failed=%d, want a clean drain", p.Dropped(), p.Failed())
	}
	var count int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM app_deliveries`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 70 {
		t.Fatalf("drained %d rows, want 70", count)
	}
}
