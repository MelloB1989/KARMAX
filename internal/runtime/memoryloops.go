package runtime

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/memorganise"
	"github.com/MelloB1989/karmax/internal/memsources"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// Gmail, Calendar, GitHub and Meet → long-term memory, and the organiser.
//
// The same syncer that reads Google Chat into memory (chatmemoryhost.go)
// reads these, each through a source in internal/memsources, each a loop of
// its own with the settings chatMemory names (KARMAX_GMAIL_MEMORY=off, ...).
// Every extraction runs on Claude Code (harnessExtract); none needs an API key.
//
//	gmail-memory     every 30m  human mail of every signed-in account (no promotions, updates, notifications)
//	calendar-memory  every 30m  calendar events created, changed or cancelled (one listing per account)
//	github-memory    every 1h   merged PRs with reviews, issues opened/closed, releases in KARMAX_GITHUB_MEMORY_ORGS
//	meet-memory      every 10m  and right after a meeting's notes are written: summary.md and its action items
//	memory-organise  daily      moves misfiled memories and duplicates to their canonical file (internal/memorganise);
//	                            off unless KARMAX_MEMORY_ORGANISE=on
//	memory-health    weekly     posts memory stats to KARMAX_MEMORY_HEALTH_SPACE; off unless KARMAX_MEMORY_HEALTH=on
//
// KARMAX_MEMORY_TRUSTED lists the people, besides the agent itself, whose
// word about other people is stored as fact; anyone else's
// claim about a person is never stored as fact.

var (
	gmailMemory = chatMemory{Loop: "gmail-memory", Service: "Gmail", Tag: "gmail", Every: "30m", Material: "emails",
		Guidance: "Each line is one email (subject, recipients, the new text of the reply). Mail from automated senders is already left out. " +
			"Keep what a person decided, asked, promised or reported; skip newsletters, receipts and notifications that slipped through.",
		Description: "Reads the human mail of every signed-in Google account every 30 minutes and keeps long-term memory in step with it: who asked, decided or promised what, filed under the person or project; outdated facts corrected."}
	calendarMemory = chatMemory{Loop: "calendar-memory", Service: "Google Calendar", Tag: "calendar", Every: "30m", Material: "calendar events",
		Guidance: "Each line is an event that was created, changed or cancelled. Keep meetings that matter later (who meets whom about what, " +
			"on which date) as a task (dated) or under the project; when an event moves or is cancelled, update or forget the memory of it. " +
			"Skip routine recurring events with nothing new, and focus time.",
		Description: "Lists every signed-in calendar every 30 minutes and files what changed: meetings scheduled, moved or cancelled, who is meeting whom about what."}
	githubMemory = chatMemory{Loop: "github-memory", Service: "GitHub", Tag: "github", Every: "1h", Material: "GitHub events",
		Guidance: "Each line is a pull request merged (with its reviews), an issue opened or closed, or a release, in one organisation. " +
			"File the change under its repository (subject: the repo name without the owner, e.g. \"billing-api\") and, when it says something " +
			"about what a person works on, under the person. People appear by GitHub login: use a full name only when memory already ties the login to one. " +
			"Skip dependency bumps and bot PRs unless they matter.",
		Description: "Reads merged pull requests (with reviews), issues opened and closed, and releases in the configured GitHub organisations every hour, and files them under their repository and people."}
	meetMemory = chatMemory{Loop: "meet-memory", Service: "Google Meet", Tag: "meet", Every: "10m", Material: "meeting notes",
		Guidance: "Each line is one meeting's notes (summary, decisions, action items) that the assistant wrote after the meeting. File what the meeting " +
			"decided and who owns which action item as category meeting, subject \"<yyyy-mm-dd> <meeting title>\"; a decision that changes " +
			"a project also goes under the project. Self-tests with no real content are one short meeting fact, nothing more.",
		Description: "Files the notes of every Google Meet meeting the assistant attended (summary, decisions, action items) into one memory file per meeting, as soon as the notes are written."}
)

// memoryTrusted reads KARMAX_MEMORY_TRUSTED (comma separated).
func memoryTrusted(getenv func(string) string) []string {
	var out []string
	for _, n := range strings.Split(getenv("KARMAX_MEMORY_TRUSTED"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// gitloomClient is the organiser's client, from the same settings the memory
// backend reads; nil when memory is not GitLoom.
func gitloomClient(getenv func(string) string) *memorganise.Client {
	key := strings.TrimSpace(getenv("GITLOOM_API_KEY"))
	if key == "" {
		return nil
	}
	base := strings.TrimSpace(getenv("GITLOOM_BASE_URL"))
	if base == "" {
		base = "https://api.gitloom.cloud" // the gitloom-go client's own default
	}
	ns := strings.TrimSpace(getenv("GITLOOM_NAMESPACE"))
	if ns == "" {
		ns = "nexus"
	}
	return &memorganise.Client{Base: base, Key: key, Namespace: ns,
		Author: strings.TrimSpace(getenv("KARMAX_MEMORY_ORGANISE_AUTHOR"))}
}

// knownSubjects lists the subjects memory has a file for (people, projects,
// org, decisions), refreshed at most every ten minutes, so an extraction
// reuses a name instead of starting a second file for it.
func knownSubjects(c *memorganise.Client) func(ctx context.Context) []string {
	if c == nil {
		return nil
	}
	var (
		mu   sync.Mutex
		at   time.Time
		last []string
	)
	return func(ctx context.Context) []string {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(at) < 10*time.Minute {
			return last
		}
		files, err := c.Files(ctx)
		if err != nil {
			return last
		}
		at, last = time.Now(), memorganise.Subjects(files)
		return last
	}
}

// memoryTune is what every memory loop is told about trust and names.
func memoryTune(d chatMemoryDeps, subjects func(ctx context.Context) []string, also func(*chatmemory.Config)) func(*chatmemory.Config) {
	trusted := memoryTrusted(d.Getenv)
	return func(c *chatmemory.Config) {
		c.Trusted = trusted
		c.Subjects = subjects
		if also != nil {
			also(c)
		}
	}
}

// startSourceMemory starts the Gmail, Calendar, GitHub and Meet memory loops
// and the organiser.
func startSourceMemory(d chatMemoryDeps, g *googleSources) {
	gl := gitloomClient(d.Getenv)
	subjects := knownSubjects(gl)
	tune := memoryTune(d, subjects, nil)
	never := func(chatmemory.Chat, string, time.Time) bool { return false }

	if g != nil && g.client != nil {
		accounts := func(service string) func(ctx context.Context) []string {
			return func(ctx context.Context) []string {
				var out []string
				for _, a := range g.client.Host().Accounts(ctx).Accounts {
					if skipReason(a, service) == "" {
						out = append(out, a.Email)
					}
				}
				return out
			}
		}
		gmailMemory.start(d, &memsources.Gmail{API: g.client, Accounts: accounts("gmail")}, tune, never)
		calendarMemory.start(d, &memsources.Calendar{API: g.client, Accounts: accounts("calendar"), Location: g.loc}, tune, never)
	}

	if orgs := splitList(d.Getenv("KARMAX_GITHUB_MEMORY_ORGS")); len(orgs) > 0 {
		gh := hostpaths.Gh()
		githubMemory.start(d, &memsources.GitHub{Orgs: orgs, GH: func(ctx context.Context, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, gh, args...)
			out, err := cmd.Output()
			if ee, ok := err.(*exec.ExitError); ok {
				return out, fmt.Errorf("gh: %w: %s", err, strings.TrimSpace(string(ee.Stderr)))
			}
			return out, err
		}}, tune, never)
	} else {
		d.Log.Info("github-memory is off: no organisations in KARMAX_GITHUB_MEMORY_ORGS")
	}

	meetDir := strings.TrimSpace(d.Getenv("KARMAX_MEET_MEMORY_DIR"))
	if meetDir == "" {
		meetDir = filepath.Join(d.Home, "meetings")
	}
	meetMemoryOn = meetMemory.start(d, &memsources.Meet{Dir: meetDir}, tune, never)

	startOrganiser(d, gl)
	startMemoryHealth(d, gl, g)
}

// meetMemoryOn says the meet-memory loop files meeting notes, so the
// meeting-notes turn need not save them itself (meetnotes.go).
var meetMemoryOn bool

func splitList(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func switchedOn(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "1", "true", "yes", "enabled":
		return true
	}
	return false
}

// startOrganiser registers memory-organise: once a day, every file off the
// taxonomy and every likely duplicate goes to its canonical file
// (internal/memorganise). It moves files in memory, so it is off unless
// KARMAX_MEMORY_ORGANISE=on.
func startOrganiser(d chatMemoryDeps, gl *memorganise.Client) {
	if gl == nil || !switchedOn(d.Getenv("KARMAX_MEMORY_ORGANISE")) {
		d.Log.Info("memory-organise is off", zap.Bool("gitloom", gl != nil))
		return
	}
	o := &memorganise.Organiser{Files: gl.Files, Body: gl.Body, Move: gl.Move,
		Ask: func(ctx context.Context, prompt string) (string, error) {
			return d.Extract(ctx, "memory-organise", prompt)
		}}
	register(d)(loopkit.Loop{
		Name:        "memory-organise",
		Description: "Once a day, moves every memory filed off the taxonomy (people, projects, org, decisions, rules, meetings) and every likely duplicate into its one canonical file, folding it in as a dated section; logs the counts per topic. It never forgets anything.",
		Schedule:    loopkit.Every(envOr(d.Getenv, "KARMAX_MEMORY_ORGANISE_EVERY", "24h")),
		Run: func(ctx context.Context, k loopkit.Kit) error {
			r, err := o.Tick(ctx)
			k.Logf("memory-organise: %s", r)
			for _, m := range r.Moved {
				k.Logf("memory-organise: moved %s -> %s (%s)", m.From, m.To, m.Why)
			}
			if d.Store != nil {
				_ = d.Store.KVSet("memory-organise", "last", time.Now().UTC().Format(time.RFC3339)+" "+r.String(), 0)
			}
			return err
		},
	})
}

// startMemoryHealth registers memory-health: once a week, a short post of
// memory's counts to a Chat space. Built, and off unless
// KARMAX_MEMORY_HEALTH=on and KARMAX_MEMORY_HEALTH_SPACE names the space.
func startMemoryHealth(d chatMemoryDeps, gl *memorganise.Client, g *googleSources) {
	space := strings.TrimSpace(d.Getenv("KARMAX_MEMORY_HEALTH_SPACE"))
	if gl == nil || g == nil || g.client == nil || !switchedOn(d.Getenv("KARMAX_MEMORY_HEALTH")) || space == "" {
		d.Log.Info("memory-health is off (KARMAX_MEMORY_HEALTH=on and KARMAX_MEMORY_HEALTH_SPACE turn it on)")
		return
	}
	account := strings.TrimSpace(d.Getenv("KARMAX_MEMORY_HEALTH_ACCOUNT"))
	register(d)(loopkit.Loop{
		Name:        "memory-health",
		Description: "Once a week, posts a short memory-health note (files per topic, misfiled files, what the organiser moved) to the configured Google Chat space.",
		Schedule:    loopkit.Cron(envOr(d.Getenv, "KARMAX_MEMORY_HEALTH_CRON", "0 0 10 * * MON")),
		Run: func(ctx context.Context, k loopkit.Kit) error {
			files, err := gl.Files(ctx)
			if err != nil {
				return err
			}
			last := ""
			if d.Store != nil {
				last, _, _ = d.Store.KVGet("memory-organise", "last")
			}
			text := memorganise.HealthNote(files, last)
			acct := account
			if acct == "" {
				if emails := chatAccounts(g.client.Host().Accounts(ctx)); len(emails) > 0 {
					acct = emails[0]
				}
			}
			if _, err := g.client.Send(ctx, acct, space, "", text); err != nil {
				return err
			}
			k.Logf("memory-health: posted to %s", space)
			return nil
		},
	})
}

func register(d chatMemoryDeps) func(loopkit.Loop) {
	if d.Register != nil {
		return d.Register
	}
	return loopkit.Register
}

func envOr(getenv func(string) string, k, def string) string {
	if v := strings.TrimSpace(getenv(k)); v != "" {
		return v
	}
	return def
}
