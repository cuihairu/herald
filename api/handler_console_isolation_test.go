package api

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/cuihairu/herald/core/apps"
	"github.com/cuihairu/herald/core/auth"
	"github.com/cuihairu/herald/internal/appplatform"
	"github.com/cuihairu/herald/internal/store"
)

// APP-M2-03 acceptance: admin vs regular users on the console face. Two
// registered users each own their apps; the matrix covers approval (admin
// only), listing, detail, creation, rotation, revocation, disable/enable —
// cross-owner reads answer 404 so foreign ids disclose nothing. App token
// scope auth is untouched (asserted last through the registry).
func TestConsoleOwnerIsolation(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = db.Close() }()

	var a *auth.Auth
	env := newTestEnv(t, func(c *Config) {
		c.Console = db
		a = auth.New(&auth.Config{
			Enabled:   true,
			SecretKey: "isolation-secret",
			AdminUser: map[string]string{"admin": "admin-password"},
		})
		c.Auth = a
	})
	a.SetRegistration(auth.RegistrationOpen, db)
	a.SetPasswordStore(db)

	registerAndLogin := func(username string) string {
		code, out := env.do(t, http.MethodPost, "/api/v1/auth/register",
			`{"username":"`+username+`","password":"`+username+`-password"}`, nil)
		if code != http.StatusOK {
			t.Fatalf("register %s: %d (%v)", username, code, out)
		}
		code, out = env.do(t, http.MethodPost, "/api/v1/auth/login",
			`{"username":"`+username+`","password":"`+username+`-password"}`, nil)
		if code != http.StatusOK {
			t.Fatalf("login %s: %d", username, code)
		}
		token, _ := out["token"].(string)
		if token == "" {
			t.Fatalf("login %s: no token", username)
		}
		return token
	}

	admin := loginTokenViaEnv(t, env, "admin", "admin-password")
	alice := registerAndLogin("alice")
	bob := registerAndLogin("bob")

	bearer := func(token string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + token}
	}

	// 1. Creation: alice's owner comes from her login identity; naming
	// somebody else is a 403; the body may omit owner_username entirely.
	code, out := env.do(t, http.MethodPost, "/api/v1/console/apps",
		`{"display_name":"Alice App"}`, bearer(alice))
	if code != http.StatusOK {
		t.Fatalf("alice create: %d (%v)", code, out)
	}
	aliceApp := dataOf(t, out)["info"].(map[string]any)["app_id"].(string)

	code, out = env.do(t, http.MethodPost, "/api/v1/console/apps",
		`{"display_name":"Evil","owner_username":"bob"}`, bearer(alice))
	if code != http.StatusForbidden {
		t.Fatalf("alice create for bob: expected 403, got %d (%v)", code, out)
	}

	code, out = env.do(t, http.MethodPost, "/api/v1/console/apps",
		`{"display_name":"Bob App","owner_username":"bob"}`, bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob create: %d (%v)", code, out)
	}
	bobApp := dataOf(t, out)["info"].(map[string]any)["app_id"].(string)
	bobSecret := dataOf(t, out)["secret"].(string)

	// 2. Listing: each regular user sees only their own; admin sees both.
	listAppIDs := func(token string) []string {
		code, out := env.do(t, http.MethodGet, "/api/v1/console/apps", "", bearer(token))
		if code != http.StatusOK {
			t.Fatalf("list: %d (%v)", code, out)
		}
		appsList := dataOf(t, out)["apps"].([]any)
		ids := []string{}
		for _, app := range appsList {
			ids = append(ids, app.(map[string]any)["app_id"].(string))
		}
		return ids
	}
	if got := listAppIDs(alice); len(got) != 1 || got[0] != aliceApp {
		t.Fatalf("alice's list: %v", got)
	}
	if got := listAppIDs(bob); len(got) != 1 || got[0] != bobApp {
		t.Fatalf("bob's list: %v", got)
	}
	if got := listAppIDs(admin); len(got) != 2 {
		t.Fatalf("admin's list should see both: %v", got)
	}

	// 3. Detail: cross-owner read answers 404 (indistinguishable from an
	// unknown id).
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/apps/"+bobApp, "", bearer(alice))
	if code != http.StatusNotFound {
		t.Fatalf("alice reads bob's detail: expected 404, got %d", code)
	}
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/apps/"+bobApp, "", bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob reads own detail: %d", code)
	}
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/apps/"+bobApp, "", bearer(admin))
	if code != http.StatusOK {
		t.Fatalf("admin reads bob's detail: %d", code)
	}

	// 4. Rotate: alice cannot rotate bob's key; bob can.
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+bobApp+"/secrets", "", bearer(alice))
	if code != http.StatusNotFound {
		t.Fatalf("alice rotates bob's key: expected 404, got %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+bobApp+"/secrets", "", bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob rotates own key: %d", code)
	}

	// 4b. App tokens keep their scope auth: bob's birth credential (still
	// valid — the revocation comes next) drives the registry through the
	// merge loader, untouched by console roles. Asserted before the
	// revocation because same-second created_at ties make the listed
	// order of the two keys arbitrary.
	reg, err := apps.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appplatform.Load(reg, db); err != nil {
		t.Fatalf("load registry: %v", err)
	}
	scopes, ok := reg.Authenticate(bobApp, bobSecret)
	if !ok {
		t.Fatal("bob's birth secret lost registry authentication after the isolation change")
	}
	if !scopes.Allows(apps.ScopeTrigger) {
		t.Errorf("trigger scope lost: %v", scopes.Strings())
	}

	// 5. Revoke: alice cannot revoke bob's key; bob can. The target is
	// whichever key is listed (the birth credential's validity was
	// already proven in 4b).
	code, out = env.do(t, http.MethodGet, "/api/v1/console/apps/"+bobApp, "", bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob detail for secrets: %d", code)
	}
	secrets := dataOf(t, out)["secrets"].([]any)
	var keyID string
	for _, s := range secrets {
		sm := s.(map[string]any)
		if sm["status"] == "active" {
			keyID = sm["id"].(string)
		}
	}
	if keyID == "" {
		t.Fatal("no active secret in bob's detail view")
	}
	code, _ = env.do(t, http.MethodDelete, "/api/v1/console/apps/"+bobApp+"/secrets/"+keyID, "", bearer(alice))
	if code != http.StatusNotFound {
		t.Fatalf("alice revokes bob's key: expected 404, got %d", code)
	}
	code, _ = env.do(t, http.MethodDelete, "/api/v1/console/apps/"+bobApp+"/secrets/"+keyID, "", bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob revokes own key: %d", code)
	}

	// 6. Disable/enable: alice cannot flip bob's app; admin can.
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+bobApp+"/disable", "", bearer(alice))
	if code != http.StatusNotFound {
		t.Fatalf("alice disables bob's app: expected 404, got %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+bobApp+"/disable", "", bearer(admin))
	if code != http.StatusOK {
		t.Fatalf("admin disables bob's app: %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+bobApp+"/enable", "", bearer(bob))
	if code != http.StatusOK {
		t.Fatalf("bob re-enables own app: %d", code)
	}

	// 7. Global management faces are admin-only: regular users get 403.
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/users", "", bearer(alice))
	if code != http.StatusForbidden {
		t.Fatalf("alice lists approval queue: expected 403, got %d", code)
	}
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/users/bob/approve", "", bearer(alice))
	if code != http.StatusForbidden {
		t.Fatalf("alice approves: expected 403, got %d", code)
	}
	// ...and the admin face still works for the admin.
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/users", "", bearer(admin))
	if code != http.StatusOK {
		t.Fatalf("admin lists approval queue: %d", code)
	}

}

// loginTokenViaEnv drives the login endpoint through the real mux.
func loginTokenViaEnv(t *testing.T, env *testEnv, username, password string) string {
	t.Helper()
	_, out := env.do(t, http.MethodPost, "/api/v1/auth/login",
		`{"username":"`+username+`","password":"`+password+`"}`, nil)
	token, _ := out["token"].(string)
	if token == "" {
		t.Fatalf("login %s: no token (%v)", username, out)
	}
	return token
}

// APP-M3-04 acceptance: the console delivery face answers one owner's
// merged delivery history (the APP-M3-03 union) behind the dashboard
// identity — provider/level filters and the since/until window land on
// both halves, the failure reason and retry count ride the rows, and a
// regular caller reading somebody else's app gets the same 404 an
// unknown id gets. The app token face keeps answering the same union.
func TestConsoleAppDeliveriesFace(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "herald.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	a := auth.New(&auth.Config{
		Enabled:   true,
		SecretKey: "console-deliveries-secret",
		AdminUser: map[string]string{"admin": "admin-password"},
	})
	a.SetRegistration(auth.RegistrationOpen, db)
	a.SetPasswordStore(db)

	_, opts := consoleE2EOpts(t)
	opts = append(opts,
		func(c *Config) { c.Console = db },
		func(c *Config) { c.AppHistory = db },
		func(c *Config) { c.Auth = a },
	)
	env := newTestEnv(t, opts...)
	registerStubEmailProvider(t, env)

	bearer := func(token string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + token}
	}
	admin := loginTokenViaEnv(t, env, "admin", "admin-password")
	code, out := env.do(t, http.MethodPost, "/api/v1/auth/register",
		`{"username":"alice","password":"alice-password"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("register alice: %d (%v)", code, out)
	}
	alice := loginTokenViaEnv(t, env, "alice", "alice-password")
	code, out = env.do(t, http.MethodPost, "/api/v1/auth/register",
		`{"username":"bob","password":"bob-password"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("register bob: %d (%v)", code, out)
	}
	bob := loginTokenViaEnv(t, env, "bob", "bob-password")

	// Alice's app, two live dispatches walked through the real deliver
	// path so the hot window holds their terminal rows.
	code, out = env.do(t, http.MethodPost, "/api/v1/console/apps",
		`{"display_name":"Alice Deliveries"}`, bearer(alice))
	if code != http.StatusOK {
		t.Fatalf("alice create: %d (%v)", code, out)
	}
	data := dataOf(t, out)
	appID, _ := data["info"].(map[string]any)["app_id"].(string)
	secret, _ := data["secret"].(string)
	if appID == "" || secret == "" {
		t.Fatalf("create response malformed: %v", data)
	}
	code, out = env.do(t, http.MethodPost, "/api/v1/apps/"+appID+"/categories",
		`{"name":"alerts","default_urgency":"urgent"}`,
		map[string]string{"Authorization": "Bearer " + secret})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("register category: %d (%v)", code, out)
	}
	liveIDs := []string{}
	for i := 0; i < 2; i++ {
		code, out = env.do(t, http.MethodPost, "/api/v1/apps/"+appID+"/dispatch",
			`{"category":"alerts","audiences":["alice"],"title":"console-`+string(rune('a'+i))+`"}`,
			map[string]string{"Authorization": "Bearer " + secret})
		if code != http.StatusOK {
			t.Fatalf("dispatch %d: %d (%v)", i, code, out)
		}
		for _, id := range dataOf(t, out)["task_ids"].([]any) {
			liveIDs = append(liveIDs, id.(string))
		}
	}
	for env.queue.Size() > 0 {
		task, err := env.queue.Pop(context.Background())
		if err != nil || task == nil {
			break
		}
		if err := env.runtime.Deliver(context.Background(), task); err != nil {
			t.Fatalf("deliver queued task: %v", err)
		}
		_ = env.queue.Ack(context.Background(), task.ID)
	}

	// The history half: an older snapshot of the first live task (the
	// restart leftover) plus two rows the hot window never held — one
	// carrying the failure reason and retry progress.
	base := time.Now().Add(-5 * time.Hour)
	hist := []*store.AppDelivery{
		{ID: liveIDs[0], AppID: appID, Provider: "email", Status: "delivered",
			AudienceID: "alice", Category: "alerts", Source: "app:" + appID,
			EventID: "evt-live", CreatedAt: base, UpdatedAt: base},
		{ID: "d-console-fail", AppID: appID, Provider: "email", Status: "failed",
			Level: "error", RetryCount: 3, LastError: "smtp 550 mailbox unavailable",
			AudienceID: "alice", Category: "alerts", Source: "app:" + appID,
			EventID: "evt-hist-1", CreatedAt: base, UpdatedAt: base},
		{ID: "d-console-old", AppID: appID, Provider: "email", Status: "delivered",
			AudienceID: "alice", Category: "alerts", Source: "app:" + appID,
			EventID: "evt-hist-2", CreatedAt: base.Add(-time.Hour), UpdatedAt: base.Add(-time.Hour)},
	}
	if err := db.SaveAppDeliveries(hist); err != nil {
		t.Fatalf("seed history: %v", err)
	}

	consoleGet := func(t *testing.T, token, query string) (int, map[string]any) {
		t.Helper()
		c, o := env.do(t, http.MethodGet, "/api/v1/console/apps/"+appID+"/deliveries"+query, "", bearer(token))
		return c, o
	}

	// The owner sees the merged union: 4 rows, newest first, the shared
	// id folded onto its newer hot-window snapshot.
	code, out = consoleGet(t, alice, "")
	if code != http.StatusOK {
		t.Fatalf("alice deliveries: %d (%v)", code, out)
	}
	data = dataOf(t, out)
	if data["total"].(float64) != 4 {
		t.Fatalf("total: want 4, got %v", data["total"])
	}
	rows, _ := data["deliveries"].([]any)
	first := rows[0].(map[string]any)
	if first["id"] != liveIDs[1] || first["status"] != "delivered" {
		t.Fatalf("newest row: want the second live task, got %v", first)
	}
	var failRow map[string]any
	sharedSeen := 0
	for _, r := range rows {
		m := r.(map[string]any)
		if m["id"] == liveIDs[0] {
			sharedSeen++
		}
		if m["status"] == "failed" {
			failRow = m
		}
	}
	if sharedSeen != 1 {
		t.Fatalf("shared id must appear once, saw %d: %v", sharedSeen, rows)
	}
	if failRow == nil || failRow["retry_count"].(float64) != 3 ||
		failRow["last_error"] != "smtp 550 mailbox unavailable" {
		t.Fatalf("failure row: want retry_count 3 + last_error, got %v", failRow)
	}

	// Cross-owner and unknown ids answer the same 404; the admin sees
	// everything; the app token face keeps the same union.
	code, _ = consoleGet(t, bob, "")
	if code != http.StatusNotFound {
		t.Fatalf("bob reads alice's deliveries: expected 404, got %d", code)
	}
	code, _ = env.do(t, http.MethodGet, "/api/v1/console/apps/does-not-exist/deliveries", "", bearer(alice))
	if code != http.StatusNotFound {
		t.Fatalf("unknown id: expected 404, got %d", code)
	}
	code, out = consoleGet(t, admin, "")
	if code != http.StatusOK || dataOf(t, out)["total"].(float64) != 4 {
		t.Fatalf("admin deliveries: %d (%v)", code, out)
	}
	code, out = env.do(t, http.MethodGet, "/api/v1/apps/"+appID+"/deliveries", "",
		map[string]string{"Authorization": "Bearer " + secret})
	if code != http.StatusOK || dataOf(t, out)["total"].(float64) != 4 {
		t.Fatalf("app token face: %d (%v)", code, out)
	}

	// Filters land on both halves: status, provider, and the RFC3339
	// since/until window.
	code, out = consoleGet(t, alice, "?status=failed")
	if code != http.StatusOK || dataOf(t, out)["total"].(float64) != 1 {
		t.Fatalf("status=failed: %d (%v)", code, out)
	}
	code, out = consoleGet(t, alice, "?provider=sms")
	if code != http.StatusOK || dataOf(t, out)["total"].(float64) != 0 {
		t.Fatalf("provider=sms: %d (%v)", code, out)
	}
	hourAgo := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	code, out = consoleGet(t, alice, "?since="+hourAgo)
	if code != http.StatusOK || dataOf(t, out)["total"].(float64) != 2 {
		t.Fatalf("since=1h: want the two hot-window rows, got %d (%v)", code, out)
	}
	code, out = consoleGet(t, alice, "?until="+hourAgo)
	if code != http.StatusOK || dataOf(t, out)["total"].(float64) != 3 {
		t.Fatalf("until=1h: want the three history rows, got %d (%v)", code, out)
	}

	// Pagination walks the union the same way the app face does.
	code, out = consoleGet(t, alice, "?limit=2&offset=3")
	if code != http.StatusOK {
		t.Fatalf("page 2: %d", code)
	}
	rows, _ = dataOf(t, out)["deliveries"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["id"] != "d-console-old" {
		t.Fatalf("page 2: want the oldest row alone, got %v", rows)
	}

	// The face's own contract: GET only, and the limit clamps at 500.
	code, _ = env.do(t, http.MethodPost, "/api/v1/console/apps/"+appID+"/deliveries", "", bearer(alice))
	if code != http.StatusMethodNotAllowed {
		t.Fatalf("POST to the deliveries face: expected 405, got %d", code)
	}
	code, out = consoleGet(t, alice, "?limit=999")
	if code != http.StatusOK || dataOf(t, out)["limit"].(float64) != 500 {
		t.Fatalf("limit clamp: %d (%v)", code, out)
	}
}
