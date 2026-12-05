// Package brief builds per-app data-statistics briefings (app-platform
// §5): a schedule (daily/weekly at HH:MM in a concrete location) defines
// closed windows, each window aggregates one app's delivery history
// through a Collector, and the snapshot renders as one text block. The
// name stays clear of core/digest, which folds notification content —
// this is the data face (§5.1: 两不相干). Delivery addressing (owner
// binding, the UI for the per-app switch, the send dedup ledger) is the
// sender's business (APP-M5-02); the engine only produces snapshots.
package brief

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Mode is the briefing cadence.
type Mode string

const (
	// Daily briefs once a day at the configured time.
	Daily Mode = "daily"
	// Weekly briefs once a week at the configured weekday and time.
	Weekly Mode = "weekly"
)

// Spec is one cadence's flip schedule in a concrete location (§5.3:
// daily/weekly + HH:MM + 时区). Weekly flips on Weekday at Hour:Minute,
// daily every day at Hour:Minute.
type Spec struct {
	Mode         Mode
	Hour, Minute int
	Weekday      time.Weekday // weekly only
	Loc          *time.Location
}

// ParseDaily parses a daily briefing time "HH:MM" in loc.
func ParseDaily(s string, loc *time.Location) (Spec, error) {
	h, m, err := parseClock(s)
	if err != nil {
		return Spec{}, err
	}
	return Spec{Mode: Daily, Hour: h, Minute: m, Loc: loc}, nil
}

// ParseWeekly parses a weekly briefing time "Weekday HH:MM" (Mon..Sun,
// or a full weekday name) in loc.
func ParseWeekly(s string, loc *time.Location) (Spec, error) {
	day, rest, err := parseWeekday(s)
	if err != nil {
		return Spec{}, err
	}
	h, m, err := parseClock(rest)
	if err != nil {
		return Spec{}, err
	}
	return Spec{Mode: Weekly, Hour: h, Minute: m, Weekday: day, Loc: loc}, nil
}

// ParseSchedule parses a mode-annotated schedule — "daily HH:MM" or
// "weekly Weekday HH:MM" — the single config key the §5 briefing loop
// runs on (APP-M5-03). An unknown mode word is an error; the clock and
// weekday parts validate through the mode parsers.
func ParseSchedule(s string, loc *time.Location) (Spec, error) {
	if rest, ok := strings.CutPrefix(s, "daily"); ok {
		return ParseDaily(rest, loc)
	}
	if rest, ok := strings.CutPrefix(s, "weekly"); ok {
		return ParseWeekly(rest, loc)
	}
	return Spec{}, fmt.Errorf("brief: unknown mode in schedule %q, want \"daily HH:MM\" or \"weekly Weekday HH:MM\"", s)
}

func parseClock(s string) (int, int, error) {
	h, m, err := parseHM(s)
	if err != nil {
		return 0, 0, err
	}
	if h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("brief: schedule time out of range, want HH:MM (00:00-23:59), got %q", s)
	}
	return h, m, nil
}

func parseHM(s string) (int, int, error) {
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("brief: want schedule time HH:MM, got %q", s)
	}
	h, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil {
		return 0, 0, fmt.Errorf("brief: want schedule time HH:MM, got %q", s)
	}
	m, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return 0, 0, fmt.Errorf("brief: want schedule time HH:MM, got %q", s)
	}
	return h, m, nil
}

func parseWeekday(s string) (time.Weekday, string, error) {
	parts := strings.SplitN(strings.TrimSpace(s), " ", 2)
	if len(parts) != 2 {
		return time.Sunday, "", fmt.Errorf("brief: want weekly schedule \"Weekday HH:MM\", got %q", s)
	}
	days := map[string]time.Weekday{
		"sun": time.Sunday, "sunday": time.Sunday,
		"mon": time.Monday, "monday": time.Monday,
		"tue": time.Tuesday, "tuesday": time.Tuesday,
		"wed": time.Wednesday, "wednesday": time.Wednesday,
		"thu": time.Thursday, "thursday": time.Thursday,
		"fri": time.Friday, "friday": time.Friday,
		"sat": time.Saturday, "saturday": time.Saturday,
	}
	day, ok := days[strings.ToLower(strings.TrimSpace(parts[0]))]
	if !ok {
		return time.Sunday, "", fmt.Errorf("brief: unknown weekday %q", parts[0])
	}
	return day, parts[1], nil
}

// Window returns the most recent closed briefing window [start, end):
// end is the schedule's flip at or before now — a briefing computed at
// the flip instant itself covers through it — and start is exactly one
// period earlier. Wall clocks align in s.Loc (nil falls back to UTC);
// the boundaries move with AddDate, so the window is calendar-aligned
// rather than a strict 24h/7d span.
func (s Spec) Window(now time.Time) (time.Time, time.Time) {
	loc := s.Loc
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	end := time.Date(local.Year(), local.Month(), local.Day(), s.Hour, s.Minute, 0, 0, loc)
	if s.Mode == Weekly {
		days := (int(local.Weekday()) - int(s.Weekday) + 7) % 7
		end = end.AddDate(0, 0, -days)
	}
	period := 1
	if s.Mode == Weekly {
		period = 7
	}
	if end.After(now) {
		end = end.AddDate(0, 0, -period)
	}
	return end.AddDate(0, 0, -period), end
}

// NameCount is one named tally row (a channel, an error group).
type NameCount struct {
	Name  string
	Count int
}

// ErrorRow is one failure-ranking row: which provider, which message,
// how many window rows ended that way.
type ErrorRow struct {
	Provider  string
	LastError string
	Count     int
}

// AppRef identifies a briefing target. Owner is the owner's username —
// the audience-registry key the sender resolves the recipient channels
// through (APP-M5-02: 收件人 = owner 用户绑定的渠道).
type AppRef struct {
	AppID       string
	DisplayName string
	Owner       string
}

// Window is a closed [Since, Until) aggregation window.
type Window struct {
	Since time.Time
	Until time.Time
}

// Prev is the comparator window: the equally long window immediately
// before the briefed one, with its delivery total.
type Prev struct {
	Win   Window
	Total int
}

// Snapshot is one app's briefing for one window — everything Render
// needs, nothing more. Rate nil means zero terminal rows in the window
// (§6: no verdict yet, not 0%); Failed counts failed+dead (§2, the
// failure side); Suppressed counts dedup-gated events (an event row
// with no deliveries). Mode is filled by the loop from its spec.
type Snapshot struct {
	App        AppRef
	Mode       Mode
	Win        Window
	Prev       *Prev
	Total      int
	Delivered  int
	Rate       *float64
	Failed     int
	Suppressed int
	Providers  []NameCount
	Errors     []ErrorRow
}

// Collector feeds the loop: the briefing targets and, per target, the
// snapshot for one window (and its comparator, when given).
type Collector interface {
	Apps() ([]AppRef, error)
	Collect(app AppRef, win Window, prev *Window) (Snapshot, error)
}

// ProviderCounts flattens a by-provider map into count-descending rows,
// name ascending breaking ties — the rendered channel list keeps one
// stable order regardless of map iteration.
func ProviderCounts(byProvider map[string]int) []NameCount {
	out := make([]NameCount, 0, len(byProvider))
	for name, n := range byProvider {
		out = append(out, NameCount{Name: name, Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Render turns a snapshot into the §5.2 text block. Missing data has
// explicit arms rather than silent blanks: an empty window says so and
// stops; a window with no terminal rows shows 成功率 —; an absent
// ranking, channel list or comparator simply drops its line. The text
// carries no trailing newline.
func Render(s Snapshot, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	label := "日报"
	if s.Mode == Weekly {
		label = "周报"
	}
	lines := []string{
		fmt.Sprintf("[Herald %s] app=%s (%s)", label, s.App.DisplayName, s.App.AppID),
		fmt.Sprintf("时间窗: %s ~ %s",
			s.Win.Since.In(loc).Format("01-02 15:04"), s.Win.Until.In(loc).Format("01-02 15:04")),
	}
	if s.Total == 0 {
		lines = append(lines, "发送 0（窗口内无投递）")
		return strings.Join(lines, "\n")
	}
	stats := "发送 " + strconv.Itoa(s.Total)
	if s.Rate == nil {
		stats += " ｜ 成功率 —"
	} else {
		stats += fmt.Sprintf(" ｜ 成功率 %.1f%%", *s.Rate*100)
	}
	if s.Failed > 0 {
		stats += " ｜ 失败 " + strconv.Itoa(s.Failed)
	}
	if s.Suppressed > 0 {
		stats += " ｜ 去重拦下 " + strconv.Itoa(s.Suppressed)
	}
	lines = append(lines, stats)
	if len(s.Providers) > 0 {
		parts := make([]string, len(s.Providers))
		for i, p := range s.Providers {
			parts[i] = fmt.Sprintf("%s %d", p.Name, p.Count)
		}
		lines = append(lines, "渠道: "+strings.Join(parts, " / "))
	}
	if len(s.Errors) > 0 {
		parts := make([]string, len(s.Errors))
		for i, e := range s.Errors {
			msg := e.LastError
			if msg == "" {
				msg = "未知错误"
			}
			parts[i] = fmt.Sprintf("%s %s ×%d", e.Provider, msg, e.Count)
		}
		lines = append(lines, "失败 TOP: "+strings.Join(parts, " / "))
	}
	if s.Prev != nil {
		switch {
		case s.Prev.Total == 0:
			lines = append(lines, "趋势: 上期无投递")
		case s.Prev.Total == s.Total:
			lines = append(lines, "趋势: 较上期 持平")
		default:
			pct := float64(s.Total-s.Prev.Total) / float64(s.Prev.Total) * 100
			lines = append(lines, fmt.Sprintf("趋势: 较上期 %+.1f%%", pct))
		}
	}
	return strings.Join(lines, "\n")
}
