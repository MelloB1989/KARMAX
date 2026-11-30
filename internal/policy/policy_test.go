package policy

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The operator's decisions are the default: act, then report; WhatsApp for
// hard-floor approvals, urgent items and what was sent as them — nothing else.
func TestTheDefaultIsActThenReport(t *testing.T) {
	p := New(Config{})
	if !p.ActFirst() {
		t.Error("the default must be to act, then report")
	}
	for c, want := range map[Class]bool{Approval: true, Urgent: true, Sent: true, Notification: false} {
		if got := p.ToWhatsApp(c); got != want {
			t.Errorf("ToWhatsApp(%s) = %v, want %v", c, got, want)
		}
	}
	if len(p.HardFloor()) != 3 {
		t.Errorf("hard floor = %v, want deletion, payments and secrets", p.HardFloor())
	}
}

// Every knob is the operator's to turn in karmax.yaml.
func TestThePolicyIsConfigurable(t *testing.T) {
	var cfg struct {
		Policy Config `yaml:"policy"`
	}
	raw := `
policy:
  autonomy: ask
  hard_floor: ["merging to main"]
  whatsapp: [approvals]
  urgency_threshold: 0.7
`
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	p := New(cfg.Policy)
	if p.ActFirst() {
		t.Error("autonomy: ask was ignored")
	}
	if p.ToWhatsApp(Urgent) || p.ToWhatsApp(Sent) || !p.ToWhatsApp(Approval) {
		t.Errorf("whatsapp classes not honoured: %+v", p)
	}
	if got := p.HardFloor(); len(got) != 1 || got[0] != "merging to main" {
		t.Errorf("hard floor = %v", got)
	}
	if !p.IsUrgent(false, 0.7) || p.IsUrgent(false, 0.69) {
		t.Error("urgency threshold not honoured")
	}
}

// An explicitly empty list means nothing reaches WhatsApp, not "use the default".
func TestAnEmptyWhatsAppListSilencesWhatsApp(t *testing.T) {
	var cfg Config
	if err := yaml.Unmarshal([]byte("whatsapp: []"), &cfg); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	for _, c := range []Class{Approval, Urgent, Sent, Notification} {
		if p.ToWhatsApp(c) {
			t.Errorf("%s still reaches WhatsApp with an empty list", c)
		}
	}
}

// Urgent is the source's flag, or the screener's urgency at the threshold.
func TestUrgentIsTheFlagOrTheThreshold(t *testing.T) {
	p := New(Config{})
	if !p.IsUrgent(true, 0) {
		t.Error("a flagged event is urgent whatever its score")
	}
	if !p.IsUrgent(false, 0.9) || p.IsUrgent(false, 0.89) {
		t.Error("the default threshold is 0.9")
	}
}

// Something that happened hours before it reached KARMAX is not "now", however
// urgent it was then: a source's catch-up after a restart or at first sight
// must not page the operator.
func TestOnlyFreshItemsCanPage(t *testing.T) {
	now := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	p := New(Config{})
	if !p.Fresh(now.Add(-90*time.Minute), now) || p.Fresh(now.Add(-3*time.Hour), now) {
		t.Error("the default freshness window is two hours")
	}
	if !p.Fresh(time.Time{}, now) || !p.Fresh(now.Add(time.Hour), now) {
		t.Error("an undated or future item (a meeting starting) is fresh")
	}
	var cfg Config
	if err := yaml.Unmarshal([]byte("urgent_max_age: 30m"), &cfg); err != nil {
		t.Fatal(err)
	}
	if New(cfg).Fresh(now.Add(-45*time.Minute), now) {
		t.Error("urgent_max_age not honoured")
	}
}

// The model is told the policy in words it can act on, generated from the
// config so it never disagrees with what the code enforces.
func TestTheBriefSaysWhatTheCodeEnforces(t *testing.T) {
	brief := New(Config{HardFloor: []string{"paying invoices"}}).Brief()
	for _, want := range []string{"Act, then report", "paying invoices", "propose", "floor", "SENT:", "urgent"} {
		if !strings.Contains(brief, want) {
			t.Errorf("the brief omits %q:\n%s", want, brief)
		}
	}
	ask := New(Config{Autonomy: "ask"}).Brief()
	if strings.Contains(ask, "Act, then report") {
		t.Errorf("an ask-first policy was briefed as act-first:\n%s", ask)
	}
	none := New(Config{WhatsApp: []string{}}).Brief()
	if strings.Contains(none, "SENT:") {
		t.Errorf("with no sent reports the model was still asked to declare sends:\n%s", none)
	}
	// Every KARMAX tool that acts as the operator records its sends, so the
	// model declares only what went out some other way — not a GitHub comment
	// or a Slack message it sent with KARMAX's own tools, which would then be
	// listed twice.
	if !strings.Contains(brief, "KARMAX's own tools") || strings.Contains(brief, "a GitHub comment, an email") {
		t.Errorf("the brief asks the model to declare sends KARMAX records itself:\n%s", brief)
	}
}

func utcAt(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Quiet hours default to 00:30-08:30 and span midnight when set to; a digest
// that falls inside them waits for their end.
func TestQuietHoursAndDigests(t *testing.T) {
	p := New(Config{Timezone: "UTC"})
	for when, quiet := range map[string]bool{
		"2026-11-30 00:29": false, "2026-11-30 00:30": true, "2026-11-30 08:29": true, "2026-11-30 08:30": false,
	} {
		if got := p.InQuiet(utcAt(t, when)); got != quiet {
			t.Errorf("InQuiet(%s) = %v, want %v", when, got, quiet)
		}
	}
	if end := p.QuietEnd(utcAt(t, "2026-11-30 03:00")); !end.Equal(utcAt(t, "2026-11-30 08:30")) {
		t.Errorf("quiet hours end at %v", end)
	}
	if next := p.NextDigest(utcAt(t, "2026-11-30 12:00")); !next.Equal(utcAt(t, "2026-11-30 19:00")) {
		t.Errorf("next digest after noon is %v, want the evening one", next)
	}
	if next := p.NextDigest(utcAt(t, "2026-11-30 19:00")); !next.Equal(utcAt(t, "2026-12-01 08:30")) {
		t.Errorf("next digest after the evening one is %v, want the morning", next)
	}

	late := New(Config{Timezone: "UTC", Quiet: &QuietHours{From: "22:00", To: "07:00"}, Digest: DigestTimes{"06:00"}})
	if !late.InQuiet(utcAt(t, "2026-11-30 23:30")) || !late.InQuiet(utcAt(t, "2026-11-30 06:59")) || late.InQuiet(utcAt(t, "2026-11-30 07:00")) {
		t.Error("quiet hours across midnight are wrong")
	}
	if next := late.NextDigest(utcAt(t, "2026-11-30 12:00")); !next.Equal(utcAt(t, "2026-12-01 07:00")) {
		t.Errorf("a digest inside quiet hours is at %v, want their end", next)
	}
}

func TestQuietHoursAndDigestsCanBeTurnedOff(t *testing.T) {
	var cfg struct {
		Policy Config `yaml:"policy"`
	}
	raw := `
policy:
  timezone: Europe/London
  quiet: off
  digest: off
  health_grace: 30m
  learn: {window: 1h, ignored_to_demote: 6}
`
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	p := New(cfg.Policy)
	if p.HasQuietHours() || p.HasDigests() {
		t.Error("quiet: off / digest: off left them on")
	}
	if p.Location().String() != "Europe/London" || p.HealthGrace() != 30*time.Minute || p.LearnWindow() != time.Hour || p.IgnoredToDemote() != 6 {
		t.Errorf("settings not read: %v %v %v %v", p.Location(), p.HealthGrace(), p.LearnWindow(), p.IgnoredToDemote())
	}
	if !p.NextDigest(time.Now()).IsZero() || !p.QuietEnd(time.Now()).IsZero() {
		t.Error("a schedule that is off still schedules")
	}

	raw = `
policy:
  quiet: {from: "23:00", to: "06:00"}
  digest: ["07:30"]
`
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if p := New(cfg.Policy); !p.HasQuietHours() || !p.HasDigests() || len(p.Unread()) != 0 {
		t.Errorf("a set schedule did not read: %v", p.Unread())
	}
	if p := New(Config{Quiet: &QuietHours{From: "25:00", To: "x"}}); !p.HasQuietHours() || len(p.Unread()) == 0 {
		t.Error("an unreadable quiet setting should fall back to the default, and say so")
	}
}

func TestPreferencesAreReadFromTheConfig(t *testing.T) {
	var cfg struct {
		Policy Config `yaml:"policy"`
	}
	raw := `
policy:
  prefer:
    - {source: aws, subject_key: account, subject: staging, level: routine}
  critical_cooldown: 30m
`
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	p := New(cfg.Policy)
	if got := p.Preferences(); len(got) != 1 || got[0].Subject != "staging" || got[0].Level != "routine" {
		t.Errorf("preferences %+v", got)
	}
	if p.CriticalCooldown() != 30*time.Minute {
		t.Errorf("cooldown %v", p.CriticalCooldown())
	}
	// A rule that would match more than meant is refused, not skipped.
	for _, bad := range []string{
		"{source: aws, subjet: staging, level: routine}",
		"{source: aws, level: critical}",
		"{level: log}",
		"{contains: ab, level: log}",
	} {
		if err := yaml.Unmarshal([]byte("policy:\n  prefer:\n    - "+bad+"\n"), &cfg); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	// Built by hand, a bad rule is skipped and reported.
	if p := New(Config{Prefer: []PreferRule{{Source: "aws", Level: "critical"}}}); len(p.Preferences()) != 0 || len(p.Unread()) != 1 {
		t.Errorf("a bad rule was used: %+v %v", p.Preferences(), p.Unread())
	}
}
