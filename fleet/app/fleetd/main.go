// Command fleetd is the agent fleet's session manager and system of record:
// it reconciles every agent every tick, archives and rotates sessions, relays
// messages across hosts, keeps the ledger and receives the agents'
// telemetry. See docs/AGENT-FLEET.md.
package fleetd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/attach"
	"github.com/MelloB1989/karmax/fleet/internal/awsdash"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/exthost"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hostfiles"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/memory"
	notes "github.com/MelloB1989/karmax/fleet/internal/notify"
	"github.com/MelloB1989/karmax/fleet/internal/otlp"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/quotaprobe"
	"github.com/MelloB1989/karmax/fleet/internal/render"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
	"github.com/MelloB1989/karmax/fleet/internal/server"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/target"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

func defaultConfig() string {
	if p := os.Getenv("FLEET_CONFIG"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".karmax", "fleet", "fleet.yaml")
}

// Main is the whole program: cmd and a fork's own main call it.
func Main() {
	safegit.ServeHelper() // cleanup's script runs its git through fleetd's gate, which fleetd serves it
	cfgPath := flag.String("config", defaultConfig(), "fleet.yaml")
	once := flag.Bool("once", false, "run one tick and exit")
	check := flag.Bool("check", false, "check the config and its tokens, then exit")
	var as []string
	flag.Func("as", "with -check: also ask each listener's check by this `NAME[:PORT]`, and fail when one refuses it; may be given more than once", func(s string) error {
		as = append(as, s)
		return nil
	})
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("fleetd: ")
	if len(as) > 0 && !*check {
		log.Fatal("-as goes with -check")
	}
	if *check {
		cfg, env, _, err := configure(*cfgPath, false)
		if err != nil {
			log.Fatal(err)
		}
		c, err := custom.Load(customFile(*cfgPath))
		if err != nil {
			log.Fatal(err)
		}
		for name, g := range c.Groups {
			if err := daemon.GroupUserIsNoLead(cfg, g.User); err != nil {
				log.Fatalf("groups.%s: %v", name, err)
			}
		}
		if err := c.Fits(daemon.AgentsOf(cfg)); err != nil {
			log.Fatalf("%s: %v", customFile(*cfgPath), err)
		}
		if err := c.MemoryFault(cfg.Memory.People()); err != nil {
			log.Fatalf("%s: %v", customFile(*cfgPath), err)
		}
		if err := exthost.Check(c); err != nil {
			log.Fatalf("%s: %v", customFile(*cfgPath), err)
		}
		boundary, _ := cfg.Memory.People()
		missing, err := daemon.CheckChatRepos(cfg, c)
		if err != nil {
			log.Fatalf("%s: %v", customFile(*cfgPath), err)
		}
		for _, w := range slices.Concat(c.Warnings(), daemon.OpenToChats(cfg, c), missing, server.SilentLeads(customFile(*cfgPath), c, boundary)) {
			fmt.Printf("%s: warning: %s\n", customFile(*cfgPath), w)
		}
		if says, err := cfg.Persona.Says(); err != nil {
			log.Fatal(err)
		} else if says != "" {
			fmt.Println(says)
		}
		if file := filepath.Join(cfg.StateDir, "fleet.db"); len(cfg.Requests.Operators) > 0 {
			if _, err := os.Stat(file); err != nil {
				fmt.Printf("%s: warning: requests.operators is not checked: %v\n", *cfgPath, err)
			} else if l, err := ledger.ReadDevices(file); err != nil {
				fmt.Printf("%s: warning: requests.operators is not checked: %v\n", *cfgPath, err)
			} else {
				says, err := namedOperators(cfg, l)
				if err != nil {
					log.Fatalf("%s: %v", *cfgPath, err)
				}
				if says != "" {
					fmt.Printf("%s: warning: %s\n", *cfgPath, says)
				}
			}
		}
		fmt.Println(cfg.KarmaxSays(env["KARMAX_API_TOKEN"] != ""))
		names, refused := server.NewNames(cfg, tailnetSelf(cfg)), false
		for _, l := range names.Says(context.Background()) {
			fmt.Println(l)
		}
		for _, name := range as {
			says, ok, err := names.Try(name)
			for _, l := range says {
				fmt.Println(l)
			}
			if err != nil {
				log.Fatalf("-as %v", err)
			}
			refused = refused || !ok
		}
		if refused {
			log.Fatalf("%s: a listener refuses a name given with -as", *cfgPath)
		}
		fmt.Printf("%s: ok\n", *cfgPath)
		return
	}
	if err := run(*cfgPath, *once); err != nil {
		log.Fatal(err)
	}
}

// namedOperators holds requests.operators against the fleet's admins: what to say of those who are none, and an error
// when nobody is left to ask.
func namedOperators(cfg *config.Config, devices []fleetapi.Device) (says string, err error) {
	var admins []string
	for _, d := range devices {
		if d.Role == fleetapi.RoleAdmin {
			admins = append(admins, d.Login)
		}
	}
	l, err := cfg.Requests.NoAdmins(admins)
	if err != nil || len(l) == 0 {
		return "", err
	}
	return "requests.operators: no admin, and so not asked: " + strings.Join(l, ", "), nil
}

// localAPI is the tailscaled of t.
func localAPI(t *config.Tailnet) *tailnet.Local {
	if t.Socket == config.TailscaleApp {
		return tailnet.MacApp()
	}
	return &tailnet.Local{Socket: t.Socket}
}

// tailnetSelf asks tailscaled for this machine's own names: the tailnet listener's, else the one that is found, as
// another listener can be reached by those names too.
func tailnetSelf(cfg *config.Config) func(context.Context) (tailnet.Peer, error) {
	status := tailnetStatus(cfg)
	return func(ctx context.Context) (tailnet.Peer, error) {
		s, err := status(ctx, false)
		if err != nil {
			return tailnet.Peer{}, err
		}
		return s.Self, nil
	}
}

// tailnetPeople asks the same tailscaled who has a device on the tailnet.
func tailnetPeople(cfg *config.Config) func(context.Context) ([]tailnet.Who, error) {
	status := tailnetStatus(cfg)
	return func(ctx context.Context) ([]tailnet.Who, error) {
		s, err := status(ctx, true)
		if err != nil {
			return nil, err
		}
		return s.People(), nil
	}
}

func tailnetStatus(cfg *config.Config) func(ctx context.Context, peers bool) (*tailnet.Status, error) {
	find := tailnet.Find
	if cfg.Tailnet != nil {
		lapi := localAPI(cfg.Tailnet)
		find = func() (tailnet.Statuser, error) { return lapi, nil }
	}
	return func(ctx context.Context, peers bool) (*tailnet.Status, error) {
		ts, err := find()
		if err != nil {
			return nil, err
		}
		return ts.Status(ctx, peers)
	}
}

// customFile is the operator's customization, beside the config.
func customFile(cfgPath string) string { return filepath.Join(filepath.Dir(cfgPath), custom.File) }

// loadEnv reads the env file, with the process environment taking precedence.
func loadEnv(path string) map[string]string {
	env, err := outbound.ReadEnv(path)
	if err != nil {
		env = map[string]string{}
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("env file %s: %v", path, err)
		}
	}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && v != "" {
			env[k] = v
		}
	}
	return env
}

// configure is the config, its env file and the API's tokens, refused as run
// would refuse them.
func configure(cfgPath string, once bool) (*config.Config, map[string]string, server.Tokens, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, nil, server.Tokens{}, err
	}
	for _, w := range cfg.Warnings {
		log.Printf("%s: warning: %s", cfgPath, w)
	}
	env := loadEnv(cfg.EnvFile)
	tokens := server.Tokens{Full: env[cfg.TokenEnv], Relay: env[cfg.RelayTokenEnv],
		OperatorSHA256: strings.ToLower(strings.TrimSpace(env[operatorHashEnv(cfg)]))}
	if env[cfg.OperatorTokenEnv] != "" {
		log.Printf("%s: %s is no longer read: fleetd keeps only its sha256, in %s; remove it", cfg.EnvFile, cfg.OperatorTokenEnv, operatorHashEnv(cfg))
	}
	if cfg.Console != nil {
		tokens.Console = env[cfg.Console.TokenEnv]
	}
	for _, n := range cfg.AgentNames() {
		if cfg.Agents[n].Sandbox {
			tokens.Sandboxes = append(tokens.Sandboxes, n) // each holds its sandbox key, not the relay token
		}
	}
	if err := checkTokens(tokens, cfg); err != nil {
		return nil, nil, server.Tokens{}, err
	}
	if tokens.Full == "" && !once {
		return nil, nil, server.Tokens{}, fmt.Errorf("%s is not set in %s: fleetd refuses to serve its API without a token", cfg.TokenEnv, cfg.EnvFile)
	}
	return cfg, env, tokens, nil
}

func run(cfgPath string, once bool) error {
	cfg, env, tokens, err := configure(cfgPath, once)
	if err != nil {
		return err
	}
	db, err := ledger.Open(filepath.Join(cfg.StateDir, "fleet.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	// fleetd starts all the same: it takes a running one to make somebody an admin.
	if l, err := db.Devices(); err != nil {
		return err
	} else if says, err := namedOperators(cfg, l); err != nil {
		log.Printf("%s: ERROR: %v", cfgPath, err)
	} else if says != "" {
		log.Printf("%s: warning: %s", cfgPath, says)
	}

	boxes := map[string]daemon.Box{}
	reads := map[string]*agent.Reads{} // by agent: its slots share its container
	for _, w := range cfg.Workers() {
		if reads[w.Agent] == nil {
			reads[w.Agent] = &agent.Reads{}
		}
		brief, err := render.Brief(cfg, w.Agent)
		if err != nil {
			return err
		}
		boxes[w.Name] = &agent.Agent{Name: w.Name, Slot: w.Slot, Voice: w.Voice, Brief: brief, Reads: reads[w.Agent], C: target.Container{Exec: cfg.Hosts[w.Host].Exec, Name: w.Container}}
	}
	o := cfg.Orchestrator
	oc := target.Container{Exec: cfg.Hosts[o.Host].Exec, Name: o.Container}
	relayDir := ""
	if o.Native {
		oc = target.Container{} // this machine: relays run under its own Claude login
		relayDir = filepath.Join(cfg.StateDir, "relay")
	}
	boxes[o.Name] = &agent.Agent{Name: o.Name, C: oc, RelayDir: relayDir}

	var push daemon.Pusher
	if cfg.Karmax.WebhookURL != "" {
		push = outbound.Webhook{URL: cfg.Karmax.WebhookURL, Secret: env[cfg.Karmax.WebhookSecretEnv]}
	}
	karmax := outbound.Karmax{Bin: cfg.Karmax.Bin, APIURL: cfg.Karmax.APIURL, APIToken: env["KARMAX_API_TOKEN"]}
	var notify daemon.Notifier
	if cfg.Karmax.NotifyOn() {
		notify = karmax
	}
	f, err := daemon.New(cfg, db, func(n string) daemon.Box { return boxes[n] }, push, notify)
	if err != nil {
		return err
	}
	f.Log = log.Printf
	if err := f.CheckLeadUser(context.Background()); err != nil {
		return err
	}
	f.LogGitModes()
	f.SetSecretsPolicy(cfg.Secrets)
	f.SetTaskProject(db.TaskProject)                  // project grants: the task's project, as the projects core files it
	f.Version, f.Started = server.Version, time.Now() // the watch snapshot's fleetd
	if karmax.APIToken != "" {
		f.Karmax = karmax // the gateway: agents call KARMAX's tools, never holding its token
	}
	if a := cfg.Karmax.Approvals; a != nil {
		if tok := env[a.TokenEnv]; tok != "" {
			f.SetAssistant(outbound.AssistantApprovals{URL: a.URL, Token: tok})
		} else {
			f.SetAssistant(nil)
			log.Printf("karmax.approvals: %s is not set in %s; the assistant's own approvals are not read", a.TokenEnv, cfg.EnvFile)
		}
	}
	if a := cfg.Karmax.Asks; a != nil {
		if tok := env[a.TokenEnv]; tok != "" {
			f.SetAsks(outbound.KarmaxAsks{URL: a.URL, Token: tok}) // project approvals reach the operator's chats
		} else {
			log.Printf("karmax.asks: %s is not set in %s; approvals go out through notify", a.TokenEnv, cfg.EnvFile)
		}
		if !cfg.Requests.InChat(a.Login, "") {
			log.Printf("karmax.asks: requests.chat_to does not name karmax.asks.login (%q); project approvals go out through notify", a.Login)
		}
	}
	if m := cfg.Memory; m.Reads() {
		if key := env[m.KeyEnv]; key != "" {
			f.Memory = &memory.Client{URL: m.URL, Key: key, Namespace: m.Namespace}
		} else {
			log.Printf("memory: %s is not set in %s; memory is off", m.KeyEnv, cfg.EnvFile)
		}
	}
	if a := cfg.AWS; a != nil {
		// The AWS tab's account: read when asked, the keys only ever in the
		// aws CLI's environment.
		f.AWSDash = awsdash.New(awsdash.Options{KeysCSV: a.KeysCSV, Regions: a.Regions, Every: a.Every,
			CostEvery: a.CostEvery, CLI: awsdash.FindCLI(a.CLI, cfg.Home),
			CacheFile: filepath.Join(cfg.StateDir, "aws-cache.json")})
	}
	f.SetClaudeTokens(quotaprobe.Prober{})
	if cfg.QuotaProbe > 0 {
		tokens := map[string]func() string{}
		for _, n := range cfg.AgentNames() {
			if a := cfg.Agents[n]; (env[a.TokenEnv] != "" || cfg.ClaudeTokens != nil) && tokens[a.Account] == nil {
				tok := env[a.TokenEnv]
				tokens[a.Account] = func() string { return f.AgentLogin(n, tok) }
			}
		}
		if o := cfg.Orchestrator; o.Native {
			tokens[o.Name] = claudeLogin(filepath.Join(cfg.Home, ".claude", ".credentials.json"))
		} else if tok := env[o.TokenEnv]; tok != "" {
			tokens[o.Name] = func() string { return tok }
		}
		f.ProbeQuota(quotaprobe.Prober{}, tokens, cfg.QuotaProbe)
	}
	f.HostStats = func(ctx context.Context, host string) ([]ledger.HostSample, error) {
		c := target.Container{Exec: cfg.Hosts[host].Exec}
		out, err := c.Host(ctx, "stats", "--no-stream", "--format", "{{json .}}")
		if err != nil {
			return nil, err
		}
		return outbound.ParseDockerStats(out, time.Now()), nil
	}

	var orchQuota atomic.Pointer[outbound.Quota]
	dash := outbound.Dashboard{DataDir: cfg.Karmax.DataDir, ID: cfg.Karmax.Dashboard}
	tick := func(ctx context.Context) {
		now := time.Now()
		tctx, cancel := context.WithTimeout(ctx, cfg.Thresholds.Tick*3)
		defer cancel()
		f.Tick(tctx, now)
		// The quota gets its own deadline: a slow tick (many workers, a loaded
		// host) must not use up the time the orchestrator's quota needs.
		qctx, qcancel := context.WithTimeout(ctx, 15*time.Second)
		defer qcancel()
		if p, live := f.Probed(o.Name, now, daemon.ProbeLive); live { // the tick has recorded it
			orchQuota.Store(&outbound.Quota{FiveHour: p.FiveHour, FiveHourResets: p.FiveHourResets, SevenDay: p.SevenDay, SevenDayResets: p.SevenDayResets})
		} else if q := harnessQuota(qctx, cfg.Karmax, karmax); q != nil {
			orchQuota.Store(q)
			_ = db.AddQuota(ledger.Quota{Account: o.Name, At: now, FiveHour: q.FiveHour, FiveResets: q.FiveHourResets,
				SevenDay: q.SevenDay, SevenResets: q.SevenDayResets, Source: "harness"})
		}
		if err := writeDashboard(dash, f, db, orchQuota.Load(), now); err != nil {
			log.Printf("dashboard: %v", err)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, f.StopJobs)
	f.StartLinks(ctx)    // hosts with link: ssh, before anything serves or ticks
	f.EndKeptApprovals() // a write filed before its host's karmax became false is never asked about
	if once {
		tick(ctx)
		f.Settle() // the passes the tick started end before the ledger closes
		stop()
		f.StopLinks(5 * time.Second) // each master closes its ssh session cleanly
		return nil
	}

	// The desk: the operator's tmux sessions on this machine, for admins.
	var ops server.Ops = f
	var dk *desk.Manager
	if cfg.Desk.On() {
		dk = desk.New(cfg.Desk.Socket, cfg.StateDir)
		dk.Log = log.Printf
		dk.Persona = cfg.Persona.Read
		if n := cfg.ChatFetch.TokenEnv; n != "" {
			dk.Hide = []string{n}
		}
		// A word to a session's Claude Code goes the way a word to the
		// orchestrator does: a relay on this machine, under its own login.
		dk.Relay = (&agent.Agent{Name: "desk", C: target.Container{}, RelayDir: filepath.Join(cfg.StateDir, "relay")}).Relay
		// A lead of its own OS user (leads.user) is reached from that user's login.
		dk.RelayAs = func(ctx context.Context, user, to, from, text string) error {
			return (&agent.Agent{Name: "desk", C: target.Container{}, User: user}).Relay(ctx, to, from, text)
		}
		dk.AtHost = f.AtHost
		// The gate of terminals (desk.terminals): a desk session that is not plainly Claude Code.
		ops = server.WithTerminals(server.WithDesk(f, dk), cfg.Desk.Terminals)
		f.SetLeadDesk(dk) // project leads run on the desk
	}
	if cfg.Skills.On() {
		ops = server.WithSkills(ops, &skills.Registry{Dirs: cfg.Skills.SkillDirs(cfg.Home), Except: cfg.Skills.Unpublished()})
	}
	// The files people attach to what they write to a session (fleet.yaml files.store).
	var attached *attach.Manager
	if dk != nil {
		attached = f.Attach(dk)
	} else {
		attached = f.Attach(nil)
	}
	if attached != nil {
		attached.Over = server.ChatFilesOver(ops)
		ops = server.WithChatFiles(ops, attached)
	}
	// What people write to a session waits in the ledger while the session takes nothing.
	queue := &server.ChatQueue{DB: f.DB(), Log: log.Printf}
	if dk != nil && cfg.Tailnet != nil {
		ops = server.WithChatQueue(ops, queue)
	}
	// The operator's own notes for the karmax skill: private, on this
	// machine, read by their side only.
	ops = server.WithKarmaxNotes(ops, cfg.Karmax.SkillNotes)
	// The files of this machine, for admins; their bulk routes on the
	// local network too, for a client there.
	var fm *hostfiles.Manager
	var lan *server.LAN
	if cfg.HostFiles.On() {
		fm = hostfiles.New(cfg.StateDir)
		fm.Log = log.Printf
		if l := cfg.HostFiles.LAN(); l != "" {
			_, port, _ := net.SplitHostPort(l)
			var err error
			if lan, err = server.NewLAN(port); err != nil {
				return fmt.Errorf("files: %w", err)
			}
		}
		ops = server.WithFiles(ops, server.HostFiles(fm), lan)
	}
	var groups *server.Groups
	var hosts atomic.Pointer[exthost.Hosts] // the extensions, once they are started
	var rights *server.RepoRights
	var notices *server.Notices
	var asks *server.Requests
	f.SetPeople(func() map[string]who.Entry {
		if groups == nil {
			return nil
		}
		return groups.Config().People
	})
	if cfg.Tailnet != nil {
		fits := daemon.AgentsOf(cfg)
		boundary, wide := cfg.Memory.People()
		groups = &server.Groups{WideMemory: wide, Boundary: boundary, Path: customFile(cfgPath), Settle: server.GroupsSettle, Log: log.Printf, Moved: f.RightsMoved, CheckUser: f.CheckGroupUser,
			Fits: func(c custom.Config) error {
				for name, g := range c.Groups {
					if err := daemon.GroupUserIsNoLead(cfg, g.User); err != nil {
						return fmt.Errorf("groups.%s: %w", name, err)
					}
				}
				return c.Fits(fits)
			},
			Tailnet: tailnetPeople(cfg),
			Tell: func(text string) {
				if notify != nil {
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
						defer cancel()
						if err := notify.Notify(ctx, "fleetd: "+text); err != nil {
							log.Printf("groups: the operator was not told: %v", err)
						}
					}()
				}
			}}
		isAdmin := func(login string) bool {
			l, err := f.AccessList()
			return err == nil && slices.ContainsFunc(l.Devices, func(d fleetapi.Device) bool {
				return d.Role == fleetapi.RoleAdmin && strings.EqualFold(d.Login, login)
			})
		}
		ownAdmin := func(c agentchat.Chat) func(device string) bool {
			return func(device string) bool {
				l, err := f.AccessList()
				return err == nil && slices.ContainsFunc(l.Devices, func(d fleetapi.Device) bool {
					return d.StableID == device && d.Role == fleetapi.RoleAdmin && strings.EqualFold(d.Login, c.Owner)
				})
			}
		}
		chats := &agentchat.Manager{SharedMemory: !wide, Persona: cfg.Persona.Read, Dir: filepath.Dir(cfgPath), Config: groups.Config, MaySet: groups.ChatMaySet, Turns: groups.ChatTurns, Wake: groups.ChatWake,
			May: func(c agentchat.Chat) bool { return groups.MayChat(c, ownAdmin(c)) }}
		if cfg.Karmax.APIURL != "" {
			chats.Memory = server.ChatMemory{Admins: isAdmin, Groups: groups, Ask: karmax.RecallFor, KeepOwn: karmax.KeepFor, Suggest: f.SuggestShared, Admin: func(c agentchat.Chat) bool { return ownAdmin(c)(c.Device) }}
		}
		rights = &server.RepoRights{Groups: groups, Log: log.Printf, Ask: func(ctx context.Context, name string, who ext.Person, repos []string) (map[string]bool, error) {
			return hosts.Load().MayRead(ctx, name, who, repos)
		}, Runs: func(name string) error { return hosts.Load().Runs(name) }}
		chats.Reads, chats.Hold = rights.Reads, rights.Hold
		if err := f.SetAgentChats(chats, func(n string) agentchat.Host {
			a, ok := cfg.Agents[n]
			if !ok {
				return nil
			}
			return agentchat.Container{C: target.Container{Exec: cfg.Hosts[a.Host].Exec, Name: a.Container}}
		}); err != nil {
			return err
		}
		if err := f.SetDevpods(chats, func(tokenEnv string) string { return loadEnv(cfg.EnvFile)[tokenEnv] }); err != nil {
			return err
		}
		if attached != nil {
			f.AttachToChats(chats, attached)
		}
		ops = server.WithAccess(ops, groups)
		if cfg.Karmax.APIURL != "" {
			people := &server.PeopleMemory{Groups: groups, Ask: karmax.RecallFor, Suggest: f.SuggestShared, Admin: isAdmin, Lead: f.LeadWork, Notes: f.ProjectNotes, Sandbox: f.Sandbox, Log: log.Printf}
			people.InPlace = boundary != "" && !cfg.Memory.Reads()
			if dk != nil {
				people.Sessions = func(ctx context.Context) ([]fleetapi.DeskSession, error) {
					l, err := dk.List(ctx, 0)
					return l.Sessions, err
				}
			}
			ops = server.WithPeopleMemory(ops, people)
			f.BriefNotes = people.BriefNotes
		}
		if dk != nil && cfg.Karmax.APIURL != "" {
			secret, err := deskMemorySecret(cfg.StateDir)
			if err != nil {
				return err
			}
			dk.MemoryURL, dk.MemorySecret = "http://"+cfg.Listen, secret
			memory := &server.DeskMemory{Began: time.Now(), Owners: dk.Owners, Groups: groups, Ask: karmax.RecallFor, Keep: karmax.KeepFor, Suggest: f.SuggestShared, Notes: f.ProjectNotes, Propose: f.ProposeMemory, Secret: secret, Log: log.Printf,
				Sessions: func(ctx context.Context) ([]fleetapi.DeskSession, error) {
					l, err := dk.List(ctx, 0)
					return l.Sessions, err
				},
				Admin:    isAdmin,
				Operator: func(s fleetapi.DeskSession) bool { return ownAdmin(agentchat.Chat{Owner: s.Owner})(s.OwnerDevice) },
				Session: func(ctx context.Context, name string) (fleetapi.DeskSession, bool) {
					l, err := dk.List(ctx, 0)
					i := slices.IndexFunc(l.Sessions, func(s fleetapi.DeskSession) bool { return s.Name == name })
					if err != nil || name == "" || i < 0 {
						return fleetapi.DeskSession{}, false
					}
					return l.Sessions[i], true
				}}
			ops = server.WithDeskMemory(ops, memory)
			dk.Told = memory.Told
			dk.MayRecall = func() bool {
				for _, g := range groups.Config().Groups {
					if slices.ContainsFunc(g.Allow, func(r allow.Rule) bool { return r.API == allow.MemoryRecall }) {
						return true
					}
				}
				return false
			}
		}
		sender := &notes.Service{DB: db, Content: cfg.Notifications.Content, Clean: f.Clean, Log: log.Printf}
		if cfg.Notifications.Expo {
			sender.Push = &notes.Expo{Token: env[cfg.Notifications.ExpoTokenEnv]}
		}
		notifier := server.WithNotify(ops, sender, groups)
		ops = notifier
		notices = &server.Notices{N: notifier, Of: f, Log: log.Printf, Chats: func() []server.ChatAnswers {
			var out []server.ChatAnswers
			for _, c := range chats.All() {
				out = append(out, server.ChatAnswers{ID: c.ID, Owner: c.Owner, Title: c.Title, Profile: c.Profile, Answered: c.Answered})
			}
			return out
		}}
		if dk != nil {
			notices.Desk, notices.Queue = dk, f.DB()
		}
		requests := &server.Requests{N: notifier, Clock: cfg.Requests, Tell: f, Questions: f, Log: log.Printf}
		if a := cfg.Karmax.Asks; a != nil && cfg.Requests.Chat {
			if tok := env[a.TokenEnv]; tok != "" {
				requests.Chat, requests.Callback = outbound.KarmaxPeople{URL: a.URL, Token: tok}, a.CallbackURL
			} else {
				log.Printf("requests.chat: %s is not set in %s; people are asked in their inboxes alone", a.TokenEnv, cfg.EnvFile)
			}
		}
		notifier.SetRequests(requests)
		asks = requests
		go sender.Run(ctx)
	}
	tokens.Leads = f.LeadProject // each project lead's own token (lead.go)
	tokens.RightsChanged = f.RightsChanged
	// A fork's extensions, as customize.yaml has them at the start. A broken
	// file stops none of fleetd: its groups wait for it, and so do these.
	conf, err := custom.Load(customFile(cfgPath))
	if err != nil {
		log.Printf("extensions: none runs until fleetd starts with a good file: %v", err)
	} else {
		started := exthost.Start(ctx, conf, f, cfg.StateDir, log.Printf)
		f.SetAsksOfLead(started.AsksOfLead)
		f.SetExtraSpans(started.Spans)
		hosts.Store(started)
		if notices != nil {
			notices.N.AskExtensions(started.NoticesRead)
			started.Ask(asks)
			started.Tell(func(from string, n ext.Notice) error {
				return notices.N.NotifyChange(from, n.To, n.Title, n.Body, n.Link, n.Key)
			})
		}
		ops = server.WithExtensions(ops, started)
	}
	if rights != nil {
		rights.Started(conf.RepoRights, err == nil)
	}
	// The local network (lan.listen): off when absent, refused with its reason when unsafe.
	local, lerr := localNet(cfg, net.InterfaceAddrs)
	if lerr != nil {
		log.Printf("local network: not started: %v", lerr)
	}
	if local != nil {
		ops = server.WithLocalNet(ops, local)
	}
	api, drain := server.DrainingHandler(ops, tokens, orchQuota.Load)
	self := tailnetSelf(cfg)
	names := server.NewNames(cfg, self)
	var servers []*http.Server
	serve := func(addr string, h http.Handler, what string, lc net.ListenConfig) {
		if addr == "" {
			return
		}
		// Which listener a request came in on: KARMAX's callback is taken on one only.
		name := map[string]string{"api": "api", "relay api": "relay", "tailnet api": "tailnet", "otlp": "otlp"}[what]
		s := newServer(names.Only(name, h))
		s.Addr = addr
		s.BaseContext = func(net.Listener) context.Context { return server.OnListener(context.Background(), name) }
		servers = append(servers, s)
		go func() {
			log.Printf("%s listening on %s", what, addr)
			ln, err := lc.Listen(ctx, "tcp", addr)
			if err == nil {
				err = s.Serve(ln)
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("%s: %v", what, err)
				stop()
			}
		}()
	}
	serve(cfg.Listen, api, "api", net.ListenConfig{})
	serve(cfg.RelayListen, api, "relay api", net.ListenConfig{})
	// Telemetry goes to the ledger through the fleet: each event moves the
	// watch stream, and a tool event is its worker's activity. A sandbox
	// sends under its own key, and its telemetry is that agent's.
	serve(cfg.OTLPListen, otlp.HandlerFor(f.Recorder(), tokens.Relay, func(bearer string) (string, bool) {
		return identity.SandboxOf(tokens.Full, bearer, tokens.Sandboxes)
	}), "otlp", net.ListenConfig{})
	if t := cfg.Tailnet; t != nil {
		// Who calls is who tailscaled says. The address is tailscale0's,
		// which a boot may not have given it yet: bound regardless.
		lapi := localAPI(t)
		log.Print(localAPILine(t.Socket, lapi.Where()))
		// The chat API's groups, read again when their file changes.
		go groups.Run(ctx)
		if dk != nil {
			go groups.EndOrphans(ctx, dk)
		}
		client := func() (custom.Client, error) {
			c, err := custom.Load(customFile(cfgPath))
			return c.Client, err
		}
		serve(t.Listen, server.Tailnet(api, lapi, f, t, server.WithClient(client), server.WithGroups(groups), server.WithHost(self), server.WithLog(f.AccessUsed), server.WithSeen(f.PersonSeen), server.WithQueue(queue)), "tailnet api",
			net.ListenConfig{Control: tailnetBind(t.Socket)})
		if local != nil {
			// The same API for the same devices, each by its key; no install and no group here.
			s := newServer(local.Handler(api, f, t, server.WithHost(self), server.WithLog(f.AccessUsed), server.WithSeen(f.PersonSeen)))
			s.BaseContext = func(net.Listener) context.Context { return server.OnListener(context.Background(), "lan") }
			servers = append(servers, s)
			go func() {
				ln, err := net.Listen("tcp", local.Listen)
				if err != nil {
					log.Printf("local network: %v", err) // the rest serves on
					return
				}
				log.Printf("local network listening on %s", local.Listen)
				if err := s.Serve(local.Listener(ln)); err != nil && !errors.Is(err, http.ErrServerClosed) {
					log.Printf("local network: %v", err)
				}
			}()
		}
		go queue.Run(ctx)
	}

	if lan != nil {
		s := newServer(names.Only("files", lan.Handler(ops)))
		s.TLSConfig = lan.TLS()
		servers = append(servers, s)
		go func() {
			addr := cfg.HostFiles.LAN()
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				log.Printf("files on the local network: %v", err) // the rest serves on
				return
			}
			log.Printf("files on the local network listening on %s", addr)
			if err := s.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("files on the local network: %v", err)
			}
		}()
	}

	log.Printf("%d agents (%d workers) on %d hosts, tick %s", len(cfg.Agents), len(cfg.WorkerNames()), len(cfg.Hosts), cfg.Thresholds.Tick)
	// The secret alerts' sender: what a restart left untold goes out now.
	alerts := make(chan struct{})
	go func() { f.RunSecretAlerts(ctx); close(alerts) }()
	go f.WatchAssistant(ctx)
	if dk != nil {
		// After a reboot, its sessions come back while the API serves;
		// then it follows their Claude Code sessions.
		go dk.Run(ctx)
		go f.WatchQuestions(ctx, dk)
	}
	tick(ctx)
	go f.RunLeadWakes(ctx) // what a restart left untold goes out now
	if m := f.Devpods(); m != nil {
		go m.Run(ctx)
	}
	if m := f.AgentChats(); m != nil {
		go m.Run(ctx) // once the first look has said which agents are up
	}
	if notices != nil {
		go notices.Run(ctx)
		go asks.Run(ctx)
	}
	if attached != nil {
		go attached.Run(ctx) // folders of sessions that ended while fleetd was away go first
	}
	// The first look was at every agent at once. From here on they are spread
	// over half a tick, so that their cost is no burst on the hosts.
	f.Spread = cfg.Thresholds.Tick / 2
	t := time.NewTicker(cfg.Thresholds.Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			// Long polls end with a 503 first, so none is answered from a
			// ledger that is closing; their callers wait for fleetd to be back.
			drain()
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			for _, s := range servers {
				_ = s.Shutdown(sctx)
			}
			cancel()
			<-alerts
			f.KeepPeople()
			f.Shutdown()                 // the plans and snapshots passes, cancelled and waited for before the ledger closes
			f.StopLinks(5 * time.Second) // the masters began closing with ctx; a host frees the forwards at once
			log.Printf("stopped")
			return nil
		case <-t.C:
			tick(ctx)
			if fm != nil {
				fm.Sweep() // the trash and broken-off uploads, hourly
			}
		}
	}
}

// harnessQuota is the orchestrator's windows as KARMAX has them, nil when it
// does not say or is not to be asked.
func harnessQuota(ctx context.Context, c config.Karmax, k outbound.Karmax) *outbound.Quota {
	if !c.QuotaOn() {
		return nil
	}
	q, err := k.Quota(ctx)
	if err != nil {
		return nil
	}
	return q
}

// writeDashboard rewrites the Fleet dashboard's data files.
func writeDashboard(d outbound.Dashboard, f *daemon.Fleet, db *ledger.DB, orch *outbound.Quota, now time.Time) error {
	if d.ID == "" {
		return nil
	}
	quota, _ := f.Quota()
	usage, _ := db.UsageBy("agent", now.Add(-7*24*time.Hour))
	all, _ := db.Events("", now.Add(-24*time.Hour))
	var events []ledger.Event
	for i := len(all) - 1; i >= 0 && len(events) < 50; i-- {
		if strings.HasPrefix(all[i].Kind, "fleet.") {
			events = append(events, all[i])
		}
	}
	return d.Write(map[string]any{
		"agents":       f.Status(now),
		"orchestrator": orch,
		"quota":        quota,
		"usage":        usage,
		"events":       events,
		"updated":      map[string]any{"at": now.UTC()},
	})
}

// operatorHashEnv is the env file's variable with the operator's token's hex sha256.
func operatorHashEnv(cfg *config.Config) string { return cfg.OperatorTokenEnv + "_SHA256" }

// checkTokens refuses a console token whose value is the full or relay
// token's: two scopes sharing one secret are one scope (the widest).
func checkTokens(t server.Tokens, cfg *config.Config) error {
	if h := t.OperatorSHA256; h != "" {
		if b, err := hex.DecodeString(h); err != nil || len(b) != sha256.Size {
			return fmt.Errorf("%s: want the operator's token's sha256, 64 hex digits", operatorHashEnv(cfg))
		}
		for _, other := range []string{t.Full, t.Relay, t.Console} {
			if other != "" && server.TokenSHA256(other) == h {
				return fmt.Errorf("%s is the hash of another fleet token: the operator's token is its own", operatorHashEnv(cfg))
			}
		}
	}
	if t.Console == "" {
		return nil
	}
	if t.Console == t.Full || t.Console == t.Relay {
		return fmt.Errorf("%s has the same value as %s or %s: the console needs a token of its own", cfg.Console.TokenEnv, cfg.TokenEnv, cfg.RelayTokenEnv)
	}
	return nil
}

// claudeLogin is this machine's Claude login's access token, read each time
// (Claude Code renews it), "" when it has run out.
func claudeLogin(file string) func() string {
	return func() string {
		b, err := os.ReadFile(file)
		if err != nil {
			return ""
		}
		var c struct {
			Oauth struct {
				Token   string `json:"accessToken"`
				Expires int64  `json:"expiresAt"`
			} `json:"claudeAiOauth"`
		}
		if json.Unmarshal(b, &c) != nil || c.Oauth.Expires <= time.Now().UnixMilli() {
			return ""
		}
		return c.Oauth.Token
	}
}

// deskMemorySecret is what the keys of the desk's memory hooks are made with,
// made once and kept in the state folder.
func deskMemorySecret(dir string) ([]byte, error) {
	file := filepath.Join(dir, "desk-memory-secret")
	b, err := os.ReadFile(file)
	if err == nil && len(b) == 32 {
		return b, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	b = make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, os.WriteFile(file, b, 0o600)
}
