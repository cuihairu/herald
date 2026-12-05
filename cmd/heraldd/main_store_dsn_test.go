package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "github.com/cuihairu/herald/internal/store" // registers the pgx driver used below
)

// APP-M1-07 acceptance for the serve wiring: store.dsn becomes the process
// database. The sqlite leg runs everywhere (dsn with the dialect left
// empty keeps the sqlite default and the file must land exactly at the
// configured path); the postgres leg runs against the compose cluster and
// proves migrations run from serve, credentials and console apps survive a
// full restart, and a self-registered account can still log in afterwards.

func serveStoreDSN(t *testing.T, cfgYAML string, httpPort int) (base string, stop func()) {
	t.Helper()
	path := writeTestConfig(t, cfgYAML)
	done := make(chan int, 1)
	go func() { done <- serveCmd([]string{"--config", path}) }()
	base = fmt.Sprintf("http://127.0.0.1:%d", httpPort)
	waitHTTPReady(t, base+"/api/v1/auth/login", 10*time.Second)
	time.Sleep(100 * time.Millisecond)
	return base, func() {
		if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatalf("send SIGTERM: %v", err)
		}
		select {
		case c := <-done:
			if c != 0 {
				t.Fatalf("serveCmd = %d, want 0", c)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("serveCmd did not return after SIGTERM")
		}
	}
}

func doJSON(t *testing.T, method, url, authHeader, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 1024)
	for {
		n, err := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	_ = resp.Body.Close()
	return resp.StatusCode, string(buf)
}

func withAPIKey(t *testing.T, method, url, key string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-API-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 1024)
	for {
		n, err := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	_ = resp.Body.Close()
	return resp.StatusCode, string(buf)
}

func loginToken(t *testing.T, base, username, password string) string {
	t.Helper()
	code, body := doJSON(t, "POST", base+"/api/v1/auth/login", "", fmt.Sprintf(`{"username":%q,"password":%q}`, username, password))
	if code != 200 {
		t.Fatalf("login %s = %d %q, want 200", username, code, body)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Token == "" {
		t.Fatalf("login token parse: %v %q", err, body)
	}
	return "Bearer " + out.Token
}

// TestServeCmdStoreDSNSqlite: store.dsn alone (dialect empty -> sqlite)
// backs the whole credential face. Minted keys survive a restart through
// that file and land exactly at the configured path — not at any
// auth.store_path default.
func TestServeCmdStoreDSNSqlite(t *testing.T) {
	dir := t.TempDir()
	httpPort := freePort(t)
	dsnPath := filepath.Join(dir, "platform.db")
	base, stop := serveStoreDSN(t, fmt.Sprintf(`
server:
  addr: 127.0.0.1:%d
websocket:
  addr: 127.0.0.1:0
queue:
  type: memory
  workers: 1
auth:
  enabled: true
  admin_user:
    dsnroot: dsnpw
  api_keys:
    cfg-static: cfg-pass
store:
  dsn: %s
`, httpPort, dsnPath), httpPort)

	login := loginToken(t, base, "dsnroot", "dsnpw")
	code, body := doJSON(t, "POST", base+"/api/v1/keys", login, `{"name":"via-dsn"}`)
	if code != 200 || !strings.Contains(body, `"key":"wm_`) {
		t.Fatalf("key mint over store.dsn = %d %q", code, body)
	}
	var mint struct {
		Data struct {
			Key string `json:"key"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &mint); err != nil {
		t.Fatal(err)
	}
	if code, body := withAPIKey(t, "GET", base+"/api/v1/keys", mint.Data.Key); code != 200 || !strings.Contains(body, `"count":1`) {
		t.Fatalf("minted key list = %d %q", code, body)
	}

	stop()

	if _, err := os.Stat(dsnPath); err != nil {
		t.Fatalf("expected the store file at the configured dsn: %v", err)
	}

	// Restart: the key minted pre-restart still authenticates.
	base, stop = serveStoreDSN(t, fmt.Sprintf(`
server:
  addr: 127.0.0.1:%d
websocket:
  addr: 127.0.0.1:0
queue:
  type: memory
  workers: 1
auth:
  enabled: true
  admin_user:
    dsnroot: dsnpw
  api_keys:
    cfg-static: cfg-pass
store:
  dsn: %s
`, httpPort, dsnPath), httpPort)
	defer stop()

	if code, body := withAPIKey(t, "GET", base+"/api/v1/keys", mint.Data.Key); code != 200 || !strings.Contains(body, `"count":1`) {
		t.Fatalf("minted key after restart = %d %q, want 200 count 1", code, body)
	}
}

// pgTestDSN mirrors the store-package leg: HERALD_TEST_PG_DSN or the
// compose mapping on host port 5433.
const pgTestDSN = "postgres://postgres:postgres@127.0.0.1:5433/postgres?sslmode=disable"

func pgServeReachable(t *testing.T, dsn string) bool {
	t.Helper()
	handle, err := sql.Open("pgx", dsn)
	if err != nil {
		return false
	}
	defer func() { _ = handle.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return handle.PingContext(ctx) == nil
}

// TestServeCmdStoreDSNPostgres: the real postgres dialect behind serveCmd.
// Registration, key minting and console app creation land in PostgreSQL;
// after a full stop/restart cycle the credentials, the minted key, the
// console app and the registered account are all still there.
func TestServeCmdStoreDSNPostgres(t *testing.T) {
	dsn := os.Getenv("HERALD_TEST_PG_DSN")
	if dsn == "" {
		dsn = pgTestDSN
	}
	if !pgServeReachable(t, dsn) {
		t.Skipf("postgres unreachable at %s (start deploy/postgres-compose.yml to run this leg)", dsn)
	}

	// Fresh cluster state per run: serve migrates on an empty database,
	// and reruns must not collide with fixtures from previous rounds. The
	// pgx driver is registered by importing the store package.
	seed, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open postgres for cleanup: %v", err)
	}
	if _, err := seed.Exec(`TRUNCATE TABLE users, apps, app_secrets, app_events, app_deliveries, cleanup_state, api_keys, user_credentials`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close cleanup handle: %v", err)
	}

	httpPort := freePort(t)
	cfgTail := fmt.Sprintf(`
server:
  addr: 127.0.0.1:%d
websocket:
  addr: 127.0.0.1:0
queue:
  type: memory
  workers: 1
auth:
  enabled: true
  admin_user:
    pgroot: pgpw
  api_keys:
    cfg-static: cfg-pass
store:
  dialect: postgres
  dsn: %s
`, httpPort, dsn)

	base, stop := serveStoreDSN(t, cfgTail, httpPort)

	// 1. Registration persists on postgres and activates under the
	// default open mode.
	code, body := doJSON(t, "POST", base+"/api/v1/auth/register", "", `{"username":"pg-registered","password":"registerpw"}`)
	if code != 200 {
		t.Fatalf("register = %d %q, want 200", code, body)
	}
	if code, body := doJSON(t, "POST", base+"/api/v1/auth/login", "", `{"username":"pg-registered","password":"registerpw"}`); code != 200 {
		t.Fatalf("registered login = %d %q, want 200", code, body)
	}

	// 2. Admin mints a dashboard key and creates a console app — both
	// writes go through the postgres face.
	login := loginToken(t, base, "pgroot", "pgpw")
	code, body = doJSON(t, "POST", base+"/api/v1/keys", login, `{"name":"pg-mint"}`)
	if code != 200 || !strings.Contains(body, `"key":"wm_`) {
		t.Fatalf("mint = %d %q", code, body)
	}
	var mint struct {
		Data struct {
			Key string `json:"key"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &mint); err != nil {
		t.Fatal(err)
	}
	code, body = doJSON(t, "POST", base+"/api/v1/console/apps", login, `{"display_name":"pg-dsn app","owner_username":"pgroot"}`)
	if code != 200 || !strings.Contains(body, `"app_id":"her_`) {
		t.Fatalf("console create = %d %q", code, body)
	}
	var created struct {
		Data struct {
			Info struct {
				AppID string `json:"app_id"`
			} `json:"info"`
			Secret string `json:"secret"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatalf("console create parse: %v %q", err, body)
	}
	if created.Data.Info.AppID == "" || created.Data.Secret == "" {
		t.Fatalf("console create payload incomplete: %q", body)
	}

	stop()

	// 3. Restart: everything above must still answer.
	base, stop = serveStoreDSN(t, cfgTail, httpPort)
	defer stop()

	if code, body := doJSON(t, "POST", base+"/api/v1/auth/login", "", `{"username":"pg-registered","password":"registerpw"}`); code != 200 {
		t.Fatalf("registered login after restart = %d %q", code, body)
	}
	if code, body := withAPIKey(t, "GET", base+"/api/v1/keys", mint.Data.Key); code != 200 || !strings.Contains(body, `"count":1`) {
		t.Fatalf("minted key after restart = %d %q, want 200 count 1", code, body)
	}
	login = loginToken(t, base, "pgroot", "pgpw")
	if code, body := doJSON(t, "GET", base+"/api/v1/console/apps", login, ""); code != 200 || !strings.Contains(body, `"count":1`) || !strings.Contains(body, created.Data.Info.AppID) {
		t.Fatalf("console apps after restart = %d %q, want the created app", code, body)
	}
}
