package api

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/cuihairu/herald/internal/appplatform"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M1-08 acceptance, PostgreSQL leg: the console credential lifecycle
// drives the real §13.1 app face over HTTP against a real PostgreSQL —
// a minted key dispatches on its first request, both rotation keys live
// at once, a revocation bites on the very next request, disable/enable
// flips immediately, concurrent rotations cannot push past the two-active
// ceiling (the mint transaction takes the apps row lock), and a restart
// — a fresh registry through the §2.3 loader over the same database —
// folds the identical auth surface. The DSN is HERALD_TEST_PG_DSN
// (deploy/postgres-compose.yml, host port 5433); with no server answering
// the leg skips so CI without a PG service stays green. No build tag:
// compile/vet coverage is unconditional.

const consoleTestDSNEnv = "HERALD_TEST_PG_DSN"

const consoleTestDSNDefault = "postgres://postgres:postgres@127.0.0.1:5433/postgres?sslmode=disable"

func newConsolePGEnv(t *testing.T) (*store.DB, *testEnv) {
	t.Helper()
	dsn := os.Getenv(consoleTestDSNEnv)
	if dsn == "" {
		dsn = consoleTestDSNDefault
	}
	handle, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Skipf("postgres driver unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := handle.PingContext(ctx); err != nil {
		_ = handle.Close()
		t.Skipf("postgres unreachable at %s (start deploy/postgres-compose.yml to run this leg)", dsn)
	}
	_ = handle.Close()

	db, err := store.OpenDialect(store.DialectPostgres, dsn)
	if err != nil {
		t.Fatalf("open pg store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := db.SetPasswordHash("admin", "bcrypt-pg-fixture"); err != nil {
		t.Fatalf("seed admin credential on pg: %v", err)
	}
	// No per-run cleanup: appids are random so rows never collide, and
	// both the admin credential and the mirrored users row are idempotent
	// upserts.

	_, opts := consoleE2EOpts(t)
	opts = append(opts, func(c *Config) { c.Console = db })
	env := newTestEnv(t, opts...)
	registerStubEmailProvider(t, env)
	return db, env
}

// pgActiveCount counts active secret rows straight from the database.
func pgActiveCount(t *testing.T, db *store.DB, appID string) int {
	t.Helper()
	secrets, err := db.ListAppSecrets(appID)
	if err != nil {
		t.Fatalf("list secrets: %v", err)
	}
	n := 0
	for _, s := range secrets {
		if s.Status == "active" {
			n++
		}
	}
	return n
}

func TestConsoleCredentialChangesReachTheAppFacePostgres(t *testing.T) {
	db, env := newConsolePGEnv(t)

	// 1. Creation: the minted key sends and queries immediately.
	appID, birth := consoleCreate(t, env, "PG Live App")
	mustAppShow(t, env, appID, birth, http.StatusOK)
	code, out := env.do(t, http.MethodPost, "/api/v1/apps/"+appID+"/categories",
		`{"name":"alerts","default_urgency":"urgent"}`, appKey(birth))
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("register category on pg: %d (%v)", code, out)
	}
	appDispatch(t, env, appID, birth)
	code, out = env.do(t, http.MethodGet, "/api/v1/apps/"+appID+"/deliveries", "", appKey(birth))
	if code != http.StatusOK {
		t.Fatalf("delivery query on pg: %d (%v)", code, out)
	}
	// The console list keeps its M1-06 view of the new app.
	code, out = env.do(t, http.MethodGet, "/api/v1/console/apps", "", nil)
	if code != http.StatusOK {
		t.Fatalf("console list on pg: %d", code)
	}
	var listed map[string]any
	for _, a := range dataOf(t, out)["apps"].([]any) {
		if m := a.(map[string]any); m["app_id"] == appID {
			listed = m
		}
	}
	if listed == nil || listed["owner_username"] != "admin" || listed["active_secrets"].(float64) != 1 {
		t.Fatalf("pg console list view wrong: %v", listed)
	}
	seedAppOK(t, env)

	// 2. Rotation: both keys dispatch (zero-downtime swap step 1).
	code, out = env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/secrets", "", nil)
	if code != http.StatusOK {
		t.Fatalf("rotate on pg: %d (%v)", code, out)
	}
	replacement, _ := dataOf(t, out)["secret"].(string)
	appDispatch(t, env, appID, birth)
	appDispatch(t, env, appID, replacement)
	if n := pgActiveCount(t, db, appID); n != 2 {
		t.Fatalf("active rows mid-rotation: %d, want 2", n)
	}

	// 3. Revocation: the predecessor 401s on the very next request.
	if code, _ = env.do(t, http.MethodDelete,
		"/api/v1/console/apps/"+appID+"/secrets/"+consoleKeyID(birth), "", nil); code != http.StatusOK {
		t.Fatalf("revoke on pg: %d", code)
	}
	mustAppShow(t, env, appID, birth, http.StatusUnauthorized)
	mustAppShow(t, env, appID, replacement, http.StatusOK)

	// 4. Disable/enable: immediate both ways.
	if code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/disable", "", nil); code != http.StatusOK {
		t.Fatalf("disable on pg: %d", code)
	}
	mustAppShow(t, env, appID, replacement, http.StatusUnauthorized)
	if code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/enable", "", nil); code != http.StatusOK {
		t.Fatalf("enable on pg: %d", code)
	}
	mustAppShow(t, env, appID, replacement, http.StatusOK)
	seedAppOK(t, env)
}

// TestConsoleConcurrentRotationPostgres is the PostgreSQL-specific leg of
// the two-active acceptance: racing mint transactions serialize on the
// apps row lock, so exactly one of the racers passes the ceiling check.
func TestConsoleConcurrentRotationPostgres(t *testing.T) {
	_, env := newConsolePGEnv(t)

	appID, birth := consoleCreate(t, env, "PG Racer")

	const racers = 6
	type result struct {
		code   int
		secret string
	}
	results := make([]result, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			code, out := env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/secrets", "", nil)
			// A conflict answer carries no data payload; decode without
			// the fatal helper — this runs off the test goroutine.
			data, _ := out["data"].(map[string]any)
			secret, _ := data["secret"].(string)
			results[i] = result{code: code, secret: secret}
		}(i)
	}
	wg.Wait()

	winners := 0
	for i, r := range results {
		switch r.code {
		case http.StatusOK:
			winners++
		case http.StatusConflict:
			if r.secret != "" {
				t.Fatalf("loser %d came back with a secret", i)
			}
		default:
			t.Fatalf("racer %d answered %d, want 200 or 409", i, r.code)
		}
	}
	if winners != 1 {
		t.Fatalf("pg race outcome: %d winners, want exactly 1 (%v)", winners, results)
	}
	mustAppShow(t, env, appID, birth, http.StatusOK)
	for _, r := range results {
		if r.code == http.StatusOK {
			mustAppShow(t, env, appID, r.secret, http.StatusOK)
		}
	}
	if ids := activeSecretIDs(t, env, appID); len(ids) != 2 {
		t.Fatalf("active rows after the pg race: %d, want 2", len(ids))
	}
}

// TestConsoleRestartConsistencyPostgres proves the settled states survive
// a restart: a fresh registry through the §2.3 loader over the same
// database folds the identical auth surface, config seed included.
func TestConsoleRestartConsistencyPostgres(t *testing.T) {
	db, env := newConsolePGEnv(t)

	appA, birthA := consoleCreate(t, env, "PG Restart A")
	code, out := env.do(t, http.MethodPost, "/api/v1/console/apps/"+appA+"/secrets", "", nil)
	if code != http.StatusOK {
		t.Fatalf("rotate A on pg: %d (%v)", code, out)
	}
	liveA, _ := dataOf(t, out)["secret"].(string)
	if code, _ = env.do(t, http.MethodDelete,
		"/api/v1/console/apps/"+appA+"/secrets/"+consoleKeyID(birthA), "", nil); code != http.StatusOK {
		t.Fatalf("revoke A on pg: %d", code)
	}
	appB, birthB := consoleCreate(t, env, "PG Restart B")
	if code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+appB+"/disable", "", nil); code != http.StatusOK {
		t.Fatalf("disable B on pg: %d", code)
	}

	// Restart: fresh registry + loader pass (the serve path), fresh HTTP
	// surface, same database.
	reg2, restartOpts := consoleE2EOpts(t)
	if _, err := appplatform.Load(reg2, db); err != nil {
		t.Fatalf("restart loader pass: %v", err)
	}
	restartOpts = append(restartOpts, func(c *Config) { c.Console = db })
	env2 := newTestEnv(t, restartOpts...)
	registerStubEmailProvider(t, env2)

	mustAppShow(t, env2, appA, birthA, http.StatusUnauthorized) // revoked stays revoked
	mustAppShow(t, env2, appA, liveA, http.StatusOK)
	mustAppShow(t, env2, appB, birthB, http.StatusUnauthorized) // disabled stays shut
	seedAppOK(t, env2)

	// The surviving key keeps full power on the restarted surface.
	code, out = env2.do(t, http.MethodPost, "/api/v1/apps/"+appA+"/categories",
		`{"name":"alerts","default_urgency":"urgent"}`, appKey(liveA))
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("re-register category after pg restart: %d (%v)", code, out)
	}
	appDispatch(t, env2, appA, liveA)
}
