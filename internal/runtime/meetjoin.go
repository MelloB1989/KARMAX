package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/sources/gcal"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// Joining meetings from the calendar (meet.auto_join).
//
// Every minute the assistant's own calendar is read for meetings starting about now. One is
// joined when the assistant is invited to it (and has not declined), it has a Meet link, and it is
// internal: the organiser and every guest are in meet.domain. Nothing about it involves a model:
// the join is `<meet.command> join`, an external helper that opens the meeting in a browser and
// connects it to the gmeet integration's meet server.

const (
	meetAutoJoinName  = "meet-autojoin"
	meetAutoJoinGroup = "meet-autojoin"
)

// autoJoinVerdict says whether an event should be joined now, and if not, why.
func autoJoinVerdict(ev gcal.Event, domain string, now time.Time, early, late time.Duration) (bool, string) {
	domain = "@" + strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), "@")
	switch {
	case strings.EqualFold(ev.Status, "cancelled"):
		return false, "cancelled"
	case ev.AllDay:
		return false, "all-day"
	case strings.TrimSpace(ev.Meet) == "":
		return false, "no Meet link"
	case ev.MyResponse == "" || strings.EqualFold(ev.MyResponse, "declined"):
		return false, "not invited, or declined"
	case !strings.HasSuffix(strings.ToLower(ev.Organizer), domain):
		return false, "organiser outside " + domain
	}
	for _, a := range ev.Attendees {
		e := strings.ToLower(strings.TrimSpace(a.Email))
		if strings.HasSuffix(e, "resource.calendar.google.com") {
			continue // a room, not a person
		}
		if !strings.HasSuffix(e, domain) {
			return false, "a guest is outside " + domain
		}
	}
	if now.Before(ev.Start.Add(-early)) {
		return false, "not started"
	}
	if now.After(ev.Start.Add(late)) || (!ev.End.IsZero() && !now.Before(ev.End)) {
		return false, "too late to join"
	}
	return true, ""
}

type meetAutoJoin struct {
	domain  string
	account string
	command string
	api     string
	early   time.Duration
	late    time.Duration
	events  func(ctx context.Context, account string, q gcal.Query) (gcal.Page, error)
	emails  func(ctx context.Context) []string
	kv      kvStore
	launch  func(name string, args ...string) error
	busy    func(ctx context.Context) bool
	now     func() time.Time
	log     *zap.Logger
}

// registerMeetAutoJoin starts the loop when auto_join is on, a gmeet integration is configured and calendars are read.
func (rt *KarmaxRuntime) registerMeetAutoJoin() {
	if rt.cfg == nil || !rt.cfg.Meet.AutoJoinOn() || rt.google == nil || rt.google.client == nil || brainURL(rt.cfg) == "" {
		return
	}
	providers := meetingProviders(rt.cfg)
	p, ok := providers["gmeet"]
	if !ok {
		return
	}
	mc := rt.cfg.Meet
	if strings.TrimSpace(mc.Command) == "" || meetDomain(rt.cfg) == "" {
		rt.log.Info("meet auto-join is off: set meet.command and meet.domain (or org.domain) to turn it on")
		return
	}
	j := &meetAutoJoin{
		domain:  meetDomain(rt.cfg),
		account: strings.TrimSpace(mc.Account),
		command: expandHome(strings.TrimSpace(mc.Command)),
		api:     meetAPIOf(p),
		early:   time.Duration(intOr(mc.JoinEarlySeconds, 30)) * time.Second,
		late:    time.Duration(intOr(mc.JoinLateMinutes, 10)) * time.Minute,
		events:  rt.google.client.Events,
		emails:  func(ctx context.Context) []string { return rt.google.client.Host().Accounts(ctx).Emails() },
		kv:      rt.store,
		now:     time.Now,
		log:     rt.log,
	}
	j.launch = j.start
	j.busy = j.inMeeting
	loopkit.Register(loopkit.Loop{
		Name: meetAutoJoinName,
		Description: "Every minute joins, at its start, a Google Meet meeting on the assistant's calendar that it is invited to " +
			"and that is internal to " + j.domain + " (meet.auto_join).",
		Schedule: loopkit.Every("1m"),
		Run:      func(ctx context.Context, _ loopkit.Kit) error { return j.tick(ctx) },
	})
	rt.log.Info("meet auto-join registered", zap.String("domain", j.domain), zap.String("command", j.command))
}

func intOr(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

func (j *meetAutoJoin) calendar(ctx context.Context) string {
	if j.account != "" {
		return j.account
	}
	for _, e := range j.emails(ctx) {
		if strings.HasSuffix(strings.ToLower(e), "@"+j.domain) {
			return e
		}
	}
	return ""
}

func (j *meetAutoJoin) tick(ctx context.Context) error {
	account := j.calendar(ctx)
	if account == "" {
		return nil
	}
	now := j.now()
	page, err := j.events(ctx, account, gcal.Query{From: now.Add(-j.late), To: now.Add(j.early + time.Minute)})
	if err != nil {
		return fmt.Errorf("meet auto-join: reading %s's calendar: %w", account, err)
	}
	for _, ev := range page.Events {
		ok, why := autoJoinVerdict(ev, j.domain, now, j.early, j.late)
		key := ev.ID + "@" + ev.Start.UTC().Format(time.RFC3339)
		if !ok {
			if why != "not started" && why != "too late to join" && why != "no Meet link" && why != "all-day" {
				if _, seen, _ := j.kv.KVGet(meetAutoJoinGroup, "skip:"+key); !seen {
					j.log.Info("meet auto-join: not joining", zap.String("event", ev.Summary), zap.String("why", why))
					_ = j.kv.KVSet(meetAutoJoinGroup, "skip:"+key, why, 48*time.Hour)
				}
			}
			continue
		}
		if _, done, _ := j.kv.KVGet(meetAutoJoinGroup, key); done {
			continue
		}
		if j.busy(ctx) {
			j.log.Info("meet auto-join: already in a meeting; not joining another", zap.String("event", ev.Summary))
			continue
		}
		_ = j.kv.KVSet(meetAutoJoinGroup, key, now.UTC().Format(time.RFC3339), 48*time.Hour)
		args := []string{"join", ev.Meet, "--event", ev.ID, "--title", ev.Summary, "--organizer", ev.Organizer}
		var guests []string
		for _, a := range ev.Attendees {
			guests = append(guests, a.Email)
		}
		if len(guests) > 0 {
			args = append(args, "--attendees", strings.Join(guests, ","))
		}
		if d := strings.TrimSpace(ev.Description); d != "" {
			if len(d) > 600 {
				d = d[:600]
			}
			args = append(args, "--brief", d)
		}
		j.log.Info("meet auto-join: joining", zap.String("event", ev.Summary), zap.String("organizer", ev.Organizer))
		if err := j.launch(j.command, args...); err != nil {
			j.log.Warn("meet auto-join: could not start the join", zap.Error(err))
		}
		return nil // one meeting at a time
	}
	return nil
}

// start runs the join command detached, logging to the meetings folder.
func (j *meetAutoJoin) start(name string, args ...string) error {
	dir := meetingsDir(nil)
	_ = os.MkdirAll(dir, 0o700)
	logf, err := os.OpenFile(filepath.Join(dir, "autojoin.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(name, args...)
	home, _ := os.UserHomeDir()
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(home, ".local/bin")+":/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin")
	cmd.Stdout, cmd.Stderr = logf, logf
	// Its own process group: the meet server it may start must outlive a
	// daemon restart, or a deploy would drop the assistant out of the meeting.
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		logf.Close()
		return err
	}
	go func() { _ = cmd.Wait(); logf.Close() }()
	return nil
}

// inMeeting asks the meet server whether a meeting is already on; a server that is down is not in one.
func (j *meetAutoJoin) inMeeting(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, j.api+"/meet/status", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var st struct {
		Active bool `json:"active"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	_ = json.Unmarshal(raw, &st)
	return st.Active
}

var _ = config.MeetConfig{}
