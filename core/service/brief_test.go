package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/core/brief"
	"github.com/cuihairu/herald/core/dedup"
	"github.com/cuihairu/herald/core/route"
	"github.com/cuihairu/herald/core/template"
)

// fakeLedger records ClaimAppBrief calls and answers store semantics:
// a window is owned unless another trigger pre-claimed it (denied).
type fakeLedger struct {
	claims []string // "appID mode status detail" rows, call order
	denied map[string]bool
	err    error
}

func (f *fakeLedger) ClaimAppBrief(appID string, until time.Time, mode, status, detail string) (bool, error) {
	f.claims = append(f.claims, appID+" "+mode+" "+status+" "+detail)
	if f.err != nil {
		return false, f.err
	}
	key := appID + "@" + until.Format(time.RFC3339)
	return !f.denied[key], nil
}

// fakeUsers resolves user references from a seeded table.
type fakeUsers struct {
	byName map[string][]audience.Endpoint
}

func (f *fakeUsers) ExpandUser(name string) ([]audience.Endpoint, bool) {
	eps, ok := f.byName[name]
	return eps, ok
}

// newBriefService wires a service with the two content providers the
// brief tests use: email enabled, webhook registered but disabled —
// the partial-failure arm needs both.
func newBriefService(t *testing.T) (*NotificationService, *mockQueue, *fakeLedger, *fakeUsers) {
	t.Helper()
	templates := template.NewManager()
	router := route.NewRouter(&route.Config{})
	runtime := newMockProviderRuntime()
	capability := core.ProviderCapability{
		PayloadKinds:   []core.PayloadKind{core.PayloadContent},
		ContentFormats: []string{"plain"},
	}
	runtime.RegisterProvider("email", &mockProvider{providerType: "email", capability: capability}, true)
	runtime.RegisterProvider("webhook", &mockProvider{providerType: "webhook", capability: capability}, false)
	queue := newMockQueue()
	svc := NewNotificationService(templates, router, runtime, dedup.NewDedup(&dedup.Config{}), queue)
	users := &fakeUsers{byName: map[string][]audience.Endpoint{
		"alice": {
			{Type: "email", Target: "alice@example.com"},
			{Type: "webhook", Target: "https://hooks.example/alice"},
		},
	}}
	svc.SetUserResolver(users)
	ledger := &fakeLedger{denied: map[string]bool{}}
	svc.SetBriefLedger(ledger)
	return svc, queue, ledger, users
}

// briefSnap builds a fully populated daily snapshot for alice's app:
// every render arm exercised, window pinned in UTC.
func briefSnap(owner string) brief.Snapshot {
	rate := 0.6
	return brief.Snapshot{
		App:  brief.AppRef{AppID: "her_x", DisplayName: "订单服务", Owner: owner},
		Mode: brief.Daily,
		Win: brief.Window{
			Since: time.Date(2026, time.December, 5, 9, 0, 0, 0, time.UTC),
			Until: time.Date(2026, time.December, 6, 9, 0, 0, 0, time.UTC),
		},
		Total:      5,
		Delivered:  3,
		Rate:       &rate,
		Failed:     2,
		Suppressed: 1,
		Providers:  []brief.NameCount{{Name: "webhook", Count: 3}, {Name: "email", Count: 2}},
		Errors:     []brief.ErrorRow{{Provider: "webhook", LastError: "dial tcp: timeout", Count: 2}},
	}
}

// TestSendBriefNilLedgerRefuses: a service without the ledger must not
// become the replica that double-sends — it refuses before anything.
func TestSendBriefNilLedgerRefuses(t *testing.T) {
	templates := template.NewManager()
	svc := NewNotificationService(templates, route.NewRouter(&route.Config{}),
		newMockProviderRuntime(), dedup.NewDedup(&dedup.Config{}), newMockQueue())
	if _, err := svc.SendBrief(briefSnap("alice"), time.UTC); err == nil {
		t.Fatal("nil ledger must refuse to send")
	}
}

// TestSendBriefUnboundOwnerSkipsWithDiagnosis: no audience binding —
// the window is claimed as skipped with the diagnosis, nothing is
// delivered, and the answer says why.
func TestSendBriefUnboundOwnerSkipsWithDiagnosis(t *testing.T) {
	svc, queue, ledger, _ := newBriefService(t)
	res, err := svc.SendBrief(briefSnap("nobody"), time.UTC)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res.Sent || res.Skipped == "" || !strings.Contains(res.Skipped, "nobody") {
		t.Fatalf("result: %+v", res)
	}
	if queue.Size() != 0 {
		t.Fatalf("tasks leaked: %d", queue.Size())
	}
	if len(ledger.claims) != 1 || !strings.Contains(ledger.claims[0], " skipped ") {
		t.Fatalf("claims: %+v", ledger.claims)
	}
}

// TestSendBriefUnboundStillClaimsTheWindow: a repeated trigger of the
// skipped window also lands on the ledger (the store ignores the
// second insert) and answers the same diagnosis — the skip is a
// recorded decision, not a silent pass.
func TestSendBriefUnboundStillClaimsTheWindow(t *testing.T) {
	svc, queue, ledger, _ := newBriefService(t)
	snap := briefSnap("nobody")
	for i := 0; i < 2; i++ {
		res, err := svc.SendBrief(snap, time.UTC)
		if err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		if res.Sent || res.Skipped == "" {
			t.Fatalf("send %d result: %+v", i, res)
		}
	}
	if len(ledger.claims) != 2 {
		t.Fatalf("claims: %+v", ledger.claims)
	}
	if queue.Size() != 0 {
		t.Fatalf("tasks leaked: %d", queue.Size())
	}
}

// TestSendBriefDeliversThroughTheNormalChain: a bound owner's snapshot
// rides the provider chain as a plain notification — one task per
// bound provider instance with the endpoint pinned as the target, the
// §5.2 header as the title and the rest as the body.
func TestSendBriefDeliversThroughTheNormalChain(t *testing.T) {
	svc, queue, ledger, _ := newBriefService(t)
	res, err := svc.SendBrief(briefSnap("alice"), time.UTC)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if !res.Sent || res.Skipped != "" {
		t.Fatalf("result: %+v", res)
	}
	if len(res.TaskIDs) != 1 || len(res.Failed) != 1 {
		t.Fatalf("channels: sent %+v failed %+v", res.TaskIDs, res.Failed)
	}
	if !strings.Contains(res.Failed[0].Error, "disabled") {
		t.Fatalf("webhook must fail disabled: %+v", res.Failed)
	}
	if queue.Size() != 1 {
		t.Fatalf("tasks: %d", queue.Size())
	}
	task := queue.tasks[0]
	if task.Provider != "email" || len(task.Targets) != 1 || task.Targets[0] != "alice@example.com" {
		t.Fatalf("task addressing: %s %+v", task.Provider, task.Targets)
	}
	if task.Level != "info" {
		t.Fatalf("level: %q", task.Level)
	}
	if want := "[Herald 日报] app=订单服务 (her_x)"; !strings.Contains(renderedText(task), want) {
		t.Fatalf("header missing from payload: %s", renderedText(task))
	}
	if !strings.Contains(renderedText(task), "发送 5") {
		t.Fatalf("body missing from payload: %s", renderedText(task))
	}
	// The window is claimed as sent, not skipped.
	if len(ledger.claims) != 1 || !strings.Contains(ledger.claims[0], " sent ") {
		t.Fatalf("claims: %+v", ledger.claims)
	}
}

// renderedText digs the plain content out of a planned task's payload.
func renderedText(task *core.DeliveryTask) string {
	if task.Payload.Content == nil {
		return ""
	}
	return task.Payload.Content.Title + "\n" + task.Payload.Content.Body
}

// TestSendBriefDuplicateWindowSkips: the ledger says the window is
// taken — the second trigger (another replica, a manual re-fire)
// delivers nothing and says so.
func TestSendBriefDuplicateWindowSkips(t *testing.T) {
	svc, queue, ledger, _ := newBriefService(t)
	snap := briefSnap("alice")
	// Another trigger owns the window already.
	ledger.denied["her_x@"+snap.Win.Until.Format(time.RFC3339)] = true
	res, err := svc.SendBrief(snap, time.UTC)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res.Sent || res.Skipped != "window already delivered" {
		t.Fatalf("result: %+v", res)
	}
	if queue.Size() != 0 {
		t.Fatalf("duplicate delivered: %d tasks", queue.Size())
	}
}

// TestSendBriefLedgerFaultSurfaces: a storage failure on the claim
// aborts the send — never deliver with the dedup guarantee down.
func TestSendBriefLedgerFaultSurfaces(t *testing.T) {
	svc, queue, ledger, _ := newBriefService(t)
	ledger.err = errors.New("storage offline")
	if _, err := svc.SendBrief(briefSnap("alice"), time.UTC); !errors.Is(err, ledger.err) {
		t.Fatalf("fault: %v", err)
	}
	if queue.Size() != 0 {
		t.Fatalf("tasks leaked past a ledger fault: %d", queue.Size())
	}
}

// TestSendBriefUnboundClaimFaultSurfaces: the skipped-status claim of
// the unbound arm surfaces ledger faults the same way the sent-status
// claim does — a wedged ledger stops the fire, it must not fall back to
// delivering past it.
func TestSendBriefUnboundClaimFaultSurfaces(t *testing.T) {
	svc, queue, ledger, users := newBriefService(t)
	users.byName["bob"] = nil
	ledger.err = errors.New("ledger wedged")
	if _, err := svc.SendBrief(briefSnap("bob"), time.UTC); !errors.Is(err, ledger.err) {
		t.Fatalf("fault: %v", err)
	}
	if queue.Size() != 0 {
		t.Fatalf("tasks leaked past an unbound-claim fault: %d", queue.Size())
	}
}

// TestSendBriefUnwiredResolverDiagnosesUnbound: a service built without
// a user resolver answers every owner as unbound — the nil-registry
// guard must degrade to the diagnosable skipped arm, not panic and not
// send.
func TestSendBriefUnwiredResolverDiagnosesUnbound(t *testing.T) {
	svc, queue, ledger, _ := newBriefService(t)
	svc.SetUserResolver(nil)
	res, err := svc.SendBrief(briefSnap("alice"), time.UTC)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res.Sent || !strings.Contains(res.Skipped, "binds no notification channel") {
		t.Fatalf("result: %+v", res)
	}
	if len(ledger.claims) != 1 || !strings.Contains(ledger.claims[0], " skipped ") {
		t.Fatalf("claims: %v", ledger.claims)
	}
	if queue.Size() != 0 {
		t.Fatalf("tasks leaked: %d", queue.Size())
	}
}

// TestSendBriefAllChannelsFailed: every expanded provider refusing
// turns the send into a diagnosable non-send.
func TestSendBriefAllChannelsFailed(t *testing.T) {
	svc, queue, _, users := newBriefService(t)
	// Only the disabled provider bound: nothing can go out.
	users.byName["bob"] = []audience.Endpoint{{Type: "webhook", Target: "https://hooks.example/bob"}}
	res, err := svc.SendBrief(briefSnap("bob"), time.UTC)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res.Sent || len(res.Failed) != 1 {
		t.Fatalf("result: %+v", res)
	}
	if queue.Size() != 0 {
		t.Fatalf("tasks leaked: %d", queue.Size())
	}
}
