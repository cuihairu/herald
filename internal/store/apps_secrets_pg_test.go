package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
)

// APP-M1-08 concurrency acceptance, store level, PostgreSQL only: racing
// mint transactions must serialize on the apps row lock so an app can
// never hold more than two active secrets. The black-box HTTP race in the
// api package cannot make the READ COMMITTED count→insert window overlap
// reliably (it spans microseconds while HTTP arrivals spread over
// milliseconds), so this leg drives the store directly through a slowed
// driver wrapper: every statement sleeps briefly AFTER it executes, which
// stretches the window to tens of milliseconds and makes the interleaving
// deterministic. With the lock, the second transaction blocks inside its
// SELECT … FOR UPDATE until the first commits and then refuses at the
// ceiling; without it, both transactions count the same one active key
// and the test fails with two winners.

// slowPGConn widens the gap between statements by sleeping after each
// executed one (never before — the FOR UPDATE lock wait itself must not
// be delayed).
type slowPGConn struct {
	driver.Conn
	delay time.Duration
}

func (c slowPGConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	qi, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	rows, err := qi.QueryContext(ctx, q, args)
	if err != nil {
		return nil, err
	}
	time.Sleep(c.delay)
	return rows, nil
}

func (c slowPGConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	ei, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	res, err := ei.ExecContext(ctx, q, args)
	if err != nil {
		return nil, err
	}
	time.Sleep(c.delay)
	return res, nil
}

type slowPGDriver struct {
	inner driver.Driver
	delay time.Duration
}

func (d slowPGDriver) Open(name string) (driver.Conn, error) {
	c, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return slowPGConn{Conn: c, delay: d.delay}, nil
}

const slowPGDriverName = "pgx-herald-slow"

var slowPGRegister sync.Once

// openSlowPostgres opens the real PostgreSQL through the slowed wrapper.
func openSlowPostgres(t *testing.T, dsn string, delay time.Duration) *DB {
	t.Helper()
	slowPGRegister.Do(func() {
		sql.Register(slowPGDriverName, slowPGDriver{inner: stdlib.GetDefaultDriver(), delay: delay})
	})
	restore := pgConnector
	pgConnector = func(dsn string) (*sql.DB, error) { return sql.Open(slowPGDriverName, dsn) }
	t.Cleanup(func() { pgConnector = restore })

	db, err := OpenDialect(DialectPostgres, dsn)
	if err != nil {
		t.Fatalf("OpenDialect(postgres, slowed): %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestConcurrentMintKeepsTwoActiveSecretsOnPostgres(t *testing.T) {
	dsn := os.Getenv(pgTestDSNEnv)
	if dsn == "" {
		dsn = pgTestDSNDefault
	}
	if !postgresReachable(t, dsn) {
		t.Skipf("postgres unreachable at %s (start deploy/postgres-compose.yml to run this leg)", dsn)
	}

	db := openSlowPostgres(t, dsn, 40*time.Millisecond)
	// The owner row via the dialect-aware exec: the users FK is real on
	// postgres, unlike the sqlite fallback. Idempotent — the test DB is
	// shared across runs (deploy/postgres-compose.yml keeps its volume).
	if _, err := db.exec(
		`INSERT INTO users (user_id, username, password_hash, status, created_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (user_id) DO NOTHING`,
		"usr_concurrency", "concurrency@example.test", "bcrypt-fixture", "active", int64(1700000000),
	); err != nil {
		t.Fatalf("seed users row: %v", err)
	}
	created, err := db.CreateAppWithSecret("usr_concurrency", "Concurrency fixture")
	if err != nil {
		t.Fatalf("CreateAppWithSecret: %v", err)
	}

	// Six racing rotations against one active key, released together.
	const racers = 6
	errs := make([]error, racers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range racers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = db.CreateAppSecret(created.Info.AppID)
		}(i)
	}
	close(start)
	wg.Wait()

	winners := 0
	for i, err := range errs {
		switch {
		case err == nil:
			winners++
		case errors.Is(err, ErrSecretLimit):
			// the ceiling refusing a racer
		default:
			t.Fatalf("racer %d failed unexpectedly: %v", i, err)
		}
	}
	if winners != 1 {
		t.Fatalf("%d of %d racing mints passed the ceiling, want exactly 1", winners, racers)
	}
	secrets, err := db.ListAppSecrets(created.Info.AppID)
	if err != nil {
		t.Fatalf("ListAppSecrets: %v", err)
	}
	active := 0
	for _, s := range secrets {
		if s.Status == "active" {
			active++
		}
	}
	if active != 2 {
		t.Fatalf("%d active rows after the race, want 2", active)
	}
}
