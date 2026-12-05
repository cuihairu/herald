package brief

import (
	"strings"
	"testing"
	"time"
)

// cst is a hermetic +08:00 zone: the window math must not depend on the
// host's tzdata.
var cst = time.FixedZone("cst", 8*3600)

func rateP(r float64) *float64 { return &r }

func date(y int, m time.Month, d, h, min int) time.Time {
	return time.Date(y, m, d, h, min, 0, 0, cst)
}

func TestParseSchedules(t *testing.T) {
	daily, err := ParseDaily("09:30", cst)
	if err != nil {
		t.Fatalf("ParseDaily: %v", err)
	}
	if daily.Mode != Daily || daily.Hour != 9 || daily.Minute != 30 || daily.Loc != cst {
		t.Fatalf("daily spec: %+v", daily)
	}
	weekly, err := ParseWeekly("Mon 08:05", cst)
	if err != nil {
		t.Fatalf("ParseWeekly: %v", err)
	}
	if weekly.Mode != Weekly || weekly.Weekday != time.Monday || weekly.Hour != 8 || weekly.Minute != 5 {
		t.Fatalf("weekly spec: %+v", weekly)
	}
	// Full weekday names and case-insensitive short forms both parse.
	if w, err := ParseWeekly(" sunday 00:00", cst); err != nil || w.Weekday != time.Sunday {
		t.Fatalf("sunday spec: %+v %v", w, err)
	}
	for _, bad := range []struct {
		name string
		fn   func(string, *time.Location) (Spec, error)
		in   string
	}{
		{"daily missing colon", ParseDaily, "9"},
		{"daily non-number", ParseDaily, "abc:00"},
		{"daily bad minute", ParseDaily, "09:ab"},
		{"daily out of range", ParseDaily, "25:00"},
		{"daily negative minute", ParseDaily, "09:-1"},
		{"weekly missing time", ParseWeekly, "Mon"},
		{"weekly unknown day", ParseWeekly, "funday 09:00"},
		{"weekly bad clock", ParseWeekly, "Mon 9"},
	} {
		if _, err := bad.fn(bad.in, cst); err == nil {
			t.Fatalf("%s: want error for %q", bad.name, bad.in)
		}
	}
}

// 2026-12-06 is a Sunday; the weekly cases walk around it deliberately.
func TestWindowDaily(t *testing.T) {
	spec, err := ParseDaily("09:00", cst)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	// Mid-window: the window that closed at 09:00 today.
	start, end := spec.Window(date(2026, time.December, 6, 10, 0))
	if !start.Equal(date(2026, time.December, 5, 9, 0)) || !end.Equal(date(2026, time.December, 6, 9, 0)) {
		t.Fatalf("mid-window: %s ~ %s", start, end)
	}
	// Before today's flip: yesterday's window is the latest closed one.
	start, end = spec.Window(date(2026, time.December, 6, 8, 0))
	if !start.Equal(date(2026, time.December, 4, 9, 0)) || !end.Equal(date(2026, time.December, 5, 9, 0)) {
		t.Fatalf("pre-flip: %s ~ %s", start, end)
	}
	// At the flip instant itself: the window that just closed ends now.
	start, end = spec.Window(date(2026, time.December, 6, 9, 0))
	if !end.Equal(date(2026, time.December, 6, 9, 0)) {
		t.Fatalf("at flip: %s ~ %s", start, end)
	}
	// The wall clock is in the spec zone; the absolute instant sits at
	// 01:00 UTC.
	if !end.Equal(time.Date(2026, time.December, 6, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("zone offset: %s", end)
	}
}

func TestWindowWeekly(t *testing.T) {
	spec, err := ParseWeekly("Mon 09:00", cst)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	// Sunday afternoon: last Monday's flip closed the week.
	start, end := spec.Window(date(2026, time.December, 6, 10, 0))
	if !start.Equal(date(2026, time.November, 23, 9, 0)) || !end.Equal(date(2026, time.November, 30, 9, 0)) {
		t.Fatalf("sunday: %s ~ %s", start, end)
	}
	// Monday before the flip: still the previous week.
	start, end = spec.Window(date(2026, time.December, 7, 8, 0))
	if !end.Equal(date(2026, time.November, 30, 9, 0)) {
		t.Fatalf("monday pre-flip: %s ~ %s", start, end)
	}
	// Monday at the flip: the week that just closed ends now.
	start, end = spec.Window(date(2026, time.December, 7, 9, 0))
	if !start.Equal(date(2026, time.November, 30, 9, 0)) || !end.Equal(date(2026, time.December, 7, 9, 0)) {
		t.Fatalf("monday at flip: %s ~ %s", start, end)
	}
	// A Sunday schedule exercises the weekday wrap (Wed walks back to
	// the previous Sunday, not across the week boundary).
	sun, err := ParseWeekly("Sun 09:00", cst)
	if err != nil {
		t.Fatalf("sun spec: %v", err)
	}
	start, end = sun.Window(date(2026, time.December, 9, 12, 0))
	if !start.Equal(date(2026, time.November, 29, 9, 0)) || !end.Equal(date(2026, time.December, 6, 9, 0)) {
		t.Fatalf("sunday spec: %s ~ %s", start, end)
	}
}

// A nil location falls back to UTC rather than the host zone.
func TestWindowNilLocFallsBackToUTC(t *testing.T) {
	spec := Spec{Mode: Daily, Hour: 9, Minute: 0}
	start, end := spec.Window(time.Date(2026, time.December, 6, 10, 0, 0, 0, time.UTC))
	if !start.Equal(time.Date(2026, time.December, 5, 9, 0, 0, 0, time.UTC)) ||
		!end.Equal(time.Date(2026, time.December, 6, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("utc fallback: %s ~ %s", start, end)
	}
}

func TestProviderCountsSortsStably(t *testing.T) {
	got := ProviderCounts(map[string]int{"email": 2, "webhook": 5, "rss": 2})
	if len(got) != 3 || got[0].Name != "webhook" || got[0].Count != 5 ||
		got[1].Name != "email" || got[2].Name != "rss" {
		t.Fatalf("order: %+v", got)
	}
	empty := ProviderCounts(nil)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty: %+v", empty)
	}
}

// The full block: every line present, both delta directions proven by
// the numbers (5 sent against 8 last window).
func TestRenderFullDaily(t *testing.T) {
	s := Snapshot{
		App:   AppRef{AppID: "her_x", DisplayName: "订单服务"},
		Mode:  Daily,
		Win:   Window{Since: date(2026, time.December, 5, 9, 0), Until: date(2026, time.December, 6, 9, 0)},
		Prev:  &Prev{Win: Window{Since: date(2026, time.December, 4, 9, 0)}, Total: 8},
		Total: 5, Delivered: 1, Rate: rateP(0.25), Failed: 3, Suppressed: 2,
		Providers: []NameCount{{Name: "webhook", Count: 3}, {Name: "email", Count: 2}},
		Errors: []ErrorRow{
			{Provider: "webhook", LastError: "dial tcp: timeout", Count: 2},
			{Provider: "email", LastError: "smtp 550 mailbox unavailable", Count: 1},
		},
	}
	want := "[Herald 日报] app=订单服务 (her_x)\n" +
		"时间窗: 12-05 09:00 ~ 12-06 09:00\n" +
		"发送 5 ｜ 成功率 25.0% ｜ 失败 3 ｜ 去重拦下 2\n" +
		"渠道: webhook 3 / email 2\n" +
		"失败 TOP: webhook dial tcp: timeout ×2 / email smtp 550 mailbox unavailable ×1\n" +
		"趋势: 较上期 -37.5%"
	if got := Render(s, cst); got != want {
		t.Fatalf("render:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestRenderWeeklyLabelAndTrendArms(t *testing.T) {
	base := Snapshot{
		App:   AppRef{AppID: "her_x", DisplayName: "订单服务"},
		Mode:  Weekly,
		Win:   Window{Since: date(2026, time.November, 30, 9, 0), Until: date(2026, time.December, 7, 9, 0)},
		Total: 12, Rate: rateP(10.0 / 12.0),
	}
	if got := Render(base, cst); !containsLine(got, "[Herald 周报] app=订单服务 (her_x)") {
		t.Fatalf("weekly label: %s", got)
	}
	// Positive delta, one decimal.
	up := base
	up.Prev = &Prev{Total: 8}
	if got := Render(up, cst); !containsLine(got, "趋势: 较上期 +50.0%") {
		t.Fatalf("positive trend: %s", got)
	}
	// Same total: 持平 instead of a signed zero.
	flat := base
	flat.Prev = &Prev{Total: 12}
	if got := Render(flat, cst); !containsLine(got, "趋势: 较上期 持平") {
		t.Fatalf("flat trend: %s", got)
	}
	// Last window had nothing: say so instead of dividing by zero.
	fresh := base
	fresh.Prev = &Prev{Total: 0}
	if got := Render(fresh, cst); !containsLine(got, "趋势: 上期无投递") {
		t.Fatalf("empty prev: %s", got)
	}
	// No comparator at all: the line drops.
	if got := Render(base, cst); containsLine(got, "趋势") {
		t.Fatalf("nil prev must drop the trend line: %s", got)
	}
	// Rounding: 1/3 shows one decimal, not a float tail.
	third := base
	third.Total, third.Prev = 4, &Prev{Total: 3}
	if got := Render(third, cst); !containsLine(got, "趋势: 较上期 +33.3%") {
		t.Fatalf("rounding: %s", got)
	}
}

// Missing-data arms: each absence is explicit, never a silent blank.
func TestRenderMissingDataArms(t *testing.T) {
	win := Window{Since: date(2026, time.December, 5, 9, 0), Until: date(2026, time.December, 6, 9, 0)}
	// Empty window: three lines even with a comparator handed in.
	empty := Snapshot{App: AppRef{AppID: "her_x", DisplayName: "订单服务"}, Mode: Daily, Win: win,
		Prev: &Prev{Total: 8}}
	want := "[Herald 日报] app=订单服务 (her_x)\n" +
		"时间窗: 12-05 09:00 ~ 12-06 09:00\n" +
		"发送 0（窗口内无投递）"
	if got := Render(empty, cst); got != want {
		t.Fatalf("empty window:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	// Zero terminal rows: no verdict, not 0% (§6).
	inflight := Snapshot{App: AppRef{AppID: "her_x", DisplayName: "订单服务"}, Mode: Daily, Win: win,
		Total: 2, Rate: nil, Providers: []NameCount{{Name: "webhook", Count: 2}}}
	if got := Render(inflight, cst); !containsLine(got, "发送 2 ｜ 成功率 —") || containsLine(got, "失败") {
		t.Fatalf("in-flight: %s", got)
	}
	// Zero failures and zero suppressions drop their segments and the
	// TOP line; a provider list still renders.
	quiet := Snapshot{App: AppRef{AppID: "her_x", DisplayName: "订单服务"}, Mode: Daily, Win: win,
		Total: 3, Rate: rateP(1), Providers: []NameCount{{Name: "email", Count: 3}}}
	if got := Render(quiet, cst); !containsLine(got, "发送 3 ｜ 成功率 100.0%") ||
		containsLine(got, "失败 TOP") || containsLine(got, "去重拦下") {
		t.Fatalf("quiet window: %s", got)
	}
	// No channel rows (a literal-built snapshot): the channel line drops.
	solitary := Snapshot{App: AppRef{AppID: "her_x", DisplayName: "订单服务"}, Mode: Daily, Win: win,
		Total: 3, Rate: rateP(1)}
	if got := Render(solitary, cst); containsLine(got, "渠道") {
		t.Fatalf("no providers: %s", got)
	}
	// A failure row without a captured message renders as 未知错误.
	blind := Snapshot{App: AppRef{AppID: "her_x", DisplayName: "订单服务"}, Mode: Daily, Win: win,
		Total: 1, Rate: rateP(0), Failed: 1,
		Errors: []ErrorRow{{Provider: "webhook", LastError: "", Count: 1}}}
	if got := Render(blind, cst); !containsLine(got, "失败 TOP: webhook 未知错误 ×1") {
		t.Fatalf("unknown error: %s", got)
	}
	// Nil location formats the window in UTC.
	utc := Snapshot{App: AppRef{AppID: "her_x", DisplayName: "订单服务"}, Mode: Daily,
		Win: Window{
			Since: time.Date(2026, time.December, 5, 9, 0, 0, 0, time.UTC),
			Until: time.Date(2026, time.December, 6, 9, 0, 0, 0, time.UTC),
		}, Total: 1, Rate: rateP(1)}
	if got := Render(utc, nil); !containsLine(got, "时间窗: 12-05 09:00 ~ 12-06 09:00") {
		t.Fatalf("nil loc: %s", got)
	}
}

func containsLine(s, sub string) bool {
	return strings.Contains(s, sub)
}

// TestParseSchedule: the mode-annotated config key (APP-M5-03) routes to
// the mode parsers and rejects unknown mode words; clock and weekday
// validation rides the parsers.
func TestParseSchedule(t *testing.T) {
	daily, err := ParseSchedule("daily 09:00", cst)
	if err != nil {
		t.Fatalf("daily: %v", err)
	}
	if daily.Mode != Daily || daily.Hour != 9 || daily.Minute != 0 {
		t.Fatalf("daily spec: %+v", daily)
	}
	weekly, err := ParseSchedule("weekly Sat 08:05", cst)
	if err != nil {
		t.Fatalf("weekly: %v", err)
	}
	if weekly.Mode != Weekly || weekly.Weekday != time.Saturday || weekly.Hour != 8 || weekly.Minute != 5 {
		t.Fatalf("weekly spec: %+v", weekly)
	}
	if _, err := ParseSchedule("hourly 09:00", cst); err == nil || !strings.Contains(err.Error(), "unknown mode") {
		t.Fatalf("unknown mode: %v", err)
	}
	// Clock and weekday faults surface through the same parsers.
	if _, err := ParseSchedule("daily 25:00", cst); err == nil {
		t.Fatal("daily clock fault must surface")
	}
	if _, err := ParseSchedule("weekly Funday 09:00", cst); err == nil {
		t.Fatal("weekly weekday fault must surface")
	}
}
