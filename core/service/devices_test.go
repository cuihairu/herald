package service

import (
	"testing"

	"github.com/cuihairu/herald/core/audience"
)

// §6 设备下发路由（APP-M7-03）：平台→provider 词表、确定性单实例挑选，
// 以及 user: 引用展开把注册设备并入 fan-out。

func TestProviderTypesForPlatform(t *testing.T) {
	if got := ProviderTypesForPlatform("android"); len(got) != 3 {
		t.Fatalf("android types: %v", got)
	}
	if got := ProviderTypesForPlatform("ios"); len(got) != 1 || got[0] != "apns" {
		t.Fatalf("ios types: %v", got)
	}
	if got := ProviderTypesForPlatform("harmony"); len(got) != 1 || got[0] != "hmspush" {
		t.Fatalf("harmony types: %v", got)
	}
	if got := ProviderTypesForPlatform("windows"); got != nil {
		t.Fatalf("unknown platform must deliver nowhere: %v", got)
	}
}

func TestPickDeviceProvider(t *testing.T) {
	instances := map[string]string{
		"push-fcm":   "fcm",
		"push-jpush": "jpush",
		"apns-main":  "apns",
		"feishu":     "feishu",
	}
	// Android rides the lexicographically-first serving instance —
	// deterministic, and never a non-push channel.
	if got := PickDeviceProvider("android", instances); got != "push-fcm" {
		t.Fatalf("android pick: %q", got)
	}
	if got := PickDeviceProvider("ios", instances); got != "apns-main" {
		t.Fatalf("ios pick: %q", got)
	}
	// A platform no registered instance serves (harmony without the
	// hmspush provider) is skipped, not force-fed a foreign namespace.
	if got := PickDeviceProvider("harmony", instances); got != "" {
		t.Fatalf("unserved platform must skip: %q", got)
	}
	if got := PickDeviceProvider("windows", instances); got != "" {
		t.Fatalf("unknown platform must skip: %q", got)
	}
	if got := PickDeviceProvider("android", nil); got != "" {
		t.Fatalf("no instances must skip: %q", got)
	}
}

type fakeDevices struct {
	byName map[string][]audience.Endpoint
}

func (f *fakeDevices) DeviceEndpoints(username string) []audience.Endpoint {
	return f.byName[username]
}

func TestUserRefExpansionFansOutDevices(t *testing.T) {
	s := NewNotificationService(nil, nil, nil, nil, nil)
	s.SetUserResolver(&fakeUsers{byName: map[string][]audience.Endpoint{
		"alice": {{Type: "feishu", Target: "alice-id"}},
	}})
	s.SetDeviceSource(&fakeDevices{byName: map[string][]audience.Endpoint{
		// Two devices on different providers, plus a stale one the
		// adapter already filtered out would not be here at all.
		"alice": {{Type: "fcm", Target: "tok-a"}, {Type: "apns", Target: "tok-b"}},
		// A user known only to the device table: no config recipient row.
		"carol": {{Type: "fcm", Target: "tok-c"}},
	}})

	// alice: config endpoint and devices ride together, bundled per
	// provider instance by the same merge as static endpoints.
	targets, err := s.expandRef("user:alice")
	if err != nil {
		t.Fatalf("expand alice: %v", err)
	}
	if len(targets) != 3 {
		t.Fatalf("alice targets = %d, want 3 (feishu + fcm + apns)", len(targets))
	}

	// carol: devices alone satisfy the reference.
	targets, err = s.expandRef("user:carol")
	if err != nil {
		t.Fatalf("expand carol: %v", err)
	}
	if len(targets) != 1 || targets[0].channel != "fcm" {
		t.Fatalf("carol targets: %+v", targets)
	}

	// dave: neither config row nor devices — genuinely unknown.
	if _, err = s.expandRef("user:dave"); err == nil {
		t.Fatal("unknown user must still fail")
	}

	// No device source wired: config-only, carol is unknown again.
	bare := NewNotificationService(nil, nil, nil, nil, nil)
	bare.SetUserResolver(&fakeUsers{byName: map[string][]audience.Endpoint{
		"alice": {{Type: "feishu", Target: "alice-id"}},
	}})
	if targets, err = bare.expandRef("user:carol"); err == nil || len(targets) != 0 {
		t.Fatalf("device-less expansion must not invent targets: %+v, %v", targets, err)
	}
}
