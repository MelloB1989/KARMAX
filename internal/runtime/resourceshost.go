package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/resources"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// newResourceMonitor builds the monitor for the configured hosts, or nil
// when resources.off is set. Probes run over ssh in batch mode; the self host
// is probed in place.
func newResourceMonitor(rc config.ResourcesConfig) *resources.Monitor {
	if rc.Off {
		return nil
	}
	hosts := make([]resources.Host, 0, len(rc.Hosts))
	for _, h := range rc.Hosts {
		hosts = append(hosts, resources.Host{
			Name: strings.TrimSpace(h.Name), SSH: strings.TrimSpace(h.SSH),
			Role: resources.Role(h.Role), Notes: strings.TrimSpace(h.Notes),
		})
	}
	m := resources.NewMonitor(hosts, resources.ExecRunner{}, durationSetting(rc.Timeout))
	// A host's line gives its age once three probes have been missed.
	m.SetStaleAfter(3 * monitorEvery(rc))
	return m
}

func monitorEvery(rc config.ResourcesConfig) time.Duration {
	if d := durationSetting(rc.Every); d > 0 {
		return d
	}
	return 5 * time.Minute
}

// registerResources starts the loops that probe the hosts and watch this
// machine's disk. Each is switchable: resources.off, host_watch.off.
func (rt *KarmaxRuntime) registerResources() {
	rt.registerResourceMonitor()
	rt.registerHostWatch()
}

func (rt *KarmaxRuntime) registerResourceMonitor() {
	mon := rt.resources
	if mon == nil {
		rt.log.Info("the resource monitor is off (resources.off)")
		return
	}
	every := monitorEvery(rt.cfg.Resources)
	loopkit.Register(loopkit.Loop{
		Name:        "resource-monitor",
		Description: "Probes the machines KARMAX may use (reachable, cores, load, free memory and disk) for every turn's context. A host that is off is shown down; it never pages.",
		Schedule:    loopkit.Every(every.String()),
		Run: func(ctx context.Context, _ loopkit.Kit) error {
			rt.probeResources(ctx)
			return nil
		},
	})
	// One probe now rather than a blank first interval.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*resources.DefaultTimeout)
		defer cancel()
		rt.probeResources(ctx)
		rt.refreshRootBrief()
	}()
	rt.log.Info("resource monitor registered", zap.Int("hosts", len(mon.Hosts())), zap.Duration("every", every))
}

// probeResources probes every host once, logging what came or went. What a
// failed probe printed goes to the daemon's log only.
func (rt *KarmaxRuntime) probeResources(ctx context.Context) {
	mon := rt.resources
	changed := mon.Tick(ctx)
	if len(changed) == 0 {
		return
	}
	for _, s := range mon.Snapshot() {
		for _, name := range changed {
			if s.Host.Name == name {
				rt.log.Info("resource-monitor: a host came or went", zap.String("host", s.Line()), zap.String("detail", s.Detail))
			}
		}
	}
	// Sessions read the brief as they start: keep it current.
	rt.refreshRootBrief()
}

func (rt *KarmaxRuntime) registerHostWatch() {
	hw := rt.cfg.Resources.HostWatch
	if hw.Off {
		rt.log.Info("host-watch is off (resources.host_watch.off)")
		return
	}
	watchEvery := hw.Every
	if durationSetting(watchEvery) <= 0 {
		watchEvery = "15m"
	}
	agentID := rt.primaryAgentID()
	home, _ := os.UserHomeDir()
	account := "self"
	if rt.resources != nil {
		account = rt.resources.Self().Host.Name
	}
	w := &resources.Watch{
		StateDir:       rt.stateDir(),
		Home:           home,
		MinFreePercent: hw.MinFreePercent,
		MinFreeGB:      hw.MinFreeGB,
		Account:        account,
		Publish: func(e sources.Event) error {
			return rt.bus.Publish(e.BusEvent(agentID))
		},
	}
	if rt.store != nil {
		w.Get, w.Set = rt.store.KVGet, rt.store.KVSet
	}
	// While the disk has room: recording a warning later needs no new block.
	w.Start()
	var lastErr string
	loopkit.Register(loopkit.Loop{
		Name:        "host-watch",
		Description: "Warns, at most once in 24 hours, before the disk KARMAX runs on fills, naming the largest directories to clean.",
		Schedule:    loopkit.Every(watchEvery),
		Run: func(ctx context.Context, _ loopkit.Kit) error {
			runHostWatch(ctx, w, rt.log, &lastErr)
			return nil
		},
	})
	rt.log.Info("host-watch registered", zap.String("every", watchEvery))
}

// runHostWatch checks the disk once. It never fails the loop: a disk that
// cannot be read, or a warning that cannot be sent, is logged once per
// distinct cause, and the next check tries again — without walking the disk
// again for a warning already composed.
func runHostWatch(ctx context.Context, w *resources.Watch, log *zap.Logger, lastErr *string) {
	fired, err := w.Check(ctx)
	switch {
	case err != nil:
		if err.Error() != *lastErr {
			log.Warn("host-watch: could not check the disk or send the warning; trying again next time", zap.Error(err))
		}
		*lastErr = err.Error()
	case fired:
		*lastErr = ""
		log.Warn("host-watch: the disk is low; the operator has been told")
	default:
		*lastErr = ""
	}
}

// installID is this install's own id, kept in the data directory and made on
// first use. "" when it can be neither read nor made.
func (rt *KarmaxRuntime) installID() string {
	return installIDIn(rt.stateDir())
}

func installIDIn(dir string) string {
	p := filepath.Join(dir, ".install-id")
	if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b))
	}
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	id := hex.EncodeToString(buf)
	_ = os.MkdirAll(dir, 0o700)
	if err := os.WriteFile(p, []byte(id+"\n"), 0o600); err != nil {
		return ""
	}
	return id
}

// unitPrefixesIn is this instance's scope-unit prefix, from its data dir and
// install id, and the one it recorded last time when that differs (the
// install id was lost and made again): units under it are still this
// instance's to reap. The current prefix is recorded for next time.
func unitPrefixesIn(dir string) (string, []string) {
	cur := harness.UnitPrefixFor(dir, installIDIn(dir))
	p := filepath.Join(dir, ".unit-prefix")
	var prev []string
	if b, err := os.ReadFile(p); err == nil {
		if old := strings.TrimSpace(string(b)); old != "" && old != cur {
			prev = append(prev, old)
		}
	}
	if len(prev) > 0 || !fileExists(p) {
		_ = os.WriteFile(p, []byte(cur+"\n"), 0o600)
	}
	return cur, prev
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// stateDir is KARMAX's data directory.
func (rt *KarmaxRuntime) stateDir() string {
	if rt.cfg != nil {
		if d := strings.TrimSpace(rt.cfg.Karmax.DataDir); d != "" {
			return expandHome(d)
		}
	}
	return hostDataDir()
}

// machinesBrief is the "Machines" section of the shared brief at the data
// root — not a repository: the heavy-work rule, and each host by name, role
// and state, rewritten when a host comes or goes. "" when resources.off.
func (rt *KarmaxRuntime) machinesBrief() string {
	if rt.resources == nil {
		return ""
	}
	return resources.SessionBrief(rt.resources.Snapshot(), rt.guardOn())
}

// taskMachinesNote is what a task's brief says about machines. The brief is
// written once into the task's workdir, which may be a checkout a session
// commits from: so it is fixed text — the rule, and where the current state
// is — with no host, address or state in it.
func (rt *KarmaxRuntime) taskMachinesNote() string {
	if rt.sessionGuard() == "" {
		return ""
	}
	return "## Machines\n\n" + resources.HeavyWorkRule + "\n\n" + resources.StatusHint + "\n"
}

// sessionGuard is the fixed rule every harness session's system prompt
// carries; "" when resources.session_guard is off.
func (rt *KarmaxRuntime) sessionGuard() string {
	if !rt.guardOn() {
		return ""
	}
	if rt.resources == nil {
		return resources.HeavyWorkRule
	}
	return resources.GuardPrompt(rt.resources.Hosts())
}

// guardOn reports whether sessions KARMAX starts are told the heavy-work
// rule (resources.session_guard; YAML booleans and on/off both read).
func (rt *KarmaxRuntime) guardOn() bool {
	if rt.cfg == nil {
		return true
	}
	return !config.SwitchOff(rt.cfg.Resources.SessionGuard)
}

// situation is what an agent's turns are told about KARMAX and the world.
func (rt *KarmaxRuntime) situation() agent.Situation {
	return agent.Situation{
		Self: rt.selfFacts,
		News: rt.latestDigest,
		// Whereabouts is wired once the store keeps phone locations: an
		// agent.LocationFunc over store.LatestLocation, and the
		// operator.whereabouts tool (agent.WhereaboutsTool) registered beside
		// it. Until then both are absent.
	}
}

// selfFacts gathers the self block's facts. Called on every turn, so it reads
// only what is already in memory: the monitor's last probe and the loop
// names kept by refreshLoopNames.
func (rt *KarmaxRuntime) selfFacts() agent.SelfFacts {
	f := agent.SelfFacts{Rule: resources.HeavyWorkRule}
	if mon := rt.resources; mon != nil {
		f.Host = mon.Describe(mon.Self())
		for _, s := range mon.Others() {
			f.Resources = append(f.Resources, s.Host.Name+" ("+string(s.Host.Role)+"): "+mon.Describe(s))
		}
	}
	f.Loops = rt.currentLoopNames()
	f.SecretGroups = rt.secretGroups()
	return f
}

// secretGroups names the secret groups, read at most once a minute.
func (rt *KarmaxRuntime) secretGroups() []string {
	rt.secretsMu.Lock()
	defer rt.secretsMu.Unlock()
	if time.Since(rt.secretsAt) > time.Minute {
		rt.secretsCache = resources.SecretGroups(expandHome(rt.cfg.Resources.SecretsDir))
		rt.secretsAt = time.Now()
	}
	return rt.secretsCache
}

// loopNamesTTL is how long the kept loop names serve before a turn reads them
// again: recipes are switched on and off while the daemon runs.
const loopNamesTTL = 5 * time.Minute

// currentLoopNames is the kept list of loops switched on, read again when it
// is older than loopNamesTTL — and only once the loop table is built
// (loopsBuilt), never on a turn that races its building.
func (rt *KarmaxRuntime) currentLoopNames() []string {
	if rt.loopsBuilt.Load() {
		if at, _ := rt.loopNamesAt.Load().(time.Time); time.Since(at) > loopNamesTTL && rt.loopNamesBusy.CompareAndSwap(false, true) {
			rt.refreshLoopNames()
			rt.loopNamesBusy.Store(false)
		}
	}
	names, _ := rt.loopNames.Load().([]string)
	return names
}

// refreshLoopNames keeps the names of the loops switched on, for the self
// block. Called once the loop table is built (startLoopkitLoops, on every
// way out), then by currentLoopNames as the list ages.
func (rt *KarmaxRuntime) refreshLoopNames() {
	var names []string
	for _, l := range rt.listLoopInfos() {
		if l.Enabled {
			names = append(names, l.Name)
		}
	}
	sort.Strings(names)
	rt.loopNames.Store(names)
	rt.loopNamesAt.Store(time.Now())
}

// Where a loop's latest output is kept, so a turn can read it without a
// search. Written by loopKit.Remember.
const (
	latestGroup = "loop-latest"
	latestTTL   = 72 * time.Hour
)

type latestOutput struct {
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// digestLoop is the loop whose latest output is the day's news, by its own
// name ("tech-news"); "" when the news block is off.
func (rt *KarmaxRuntime) digestLoop() string {
	if rt == nil || rt.cfg == nil {
		return ""
	}
	d := strings.TrimSpace(rt.cfg.Resources.DigestLoop)
	switch {
	case d == "":
		return "tech-news"
	case strings.EqualFold(d, "off"):
		return ""
	}
	return strings.TrimPrefix(d, "recipe:")
}

// keepLatest records what the digest loop last remembered, under the
// loop's own name: a recipe runs as "recipe:<name>", a compiled loop as
// "<name>", and both are the same digest. Any other loop's line costs nothing.
func (rt *KarmaxRuntime) keepLatest(loop, text string) {
	d := rt.digestLoop()
	if d == "" || (loop != d && loop != "recipe:"+d) || rt.store == nil || strings.TrimSpace(text) == "" {
		return
	}
	// Screened as memory screens it: the digest is web-derived, and what is
	// kept here sits in every turn for two days. (The turn still fences it.)
	if err := safety.CheckWrite(text); err != nil {
		rt.log.Warn("the digest loop's output was refused for the news block", zap.String("loop", loop), zap.Error(err))
		return
	}
	b, _ := json.Marshal(latestOutput{Text: text, At: time.Now()})
	if err := rt.store.KVSet(latestGroup, d, string(b), latestTTL); err != nil {
		rt.log.Debug("could not keep the digest loop's latest output", zap.String("loop", loop), zap.Error(err))
	}
}

// latestDigest is the digest loop's latest output.
func (rt *KarmaxRuntime) latestDigest() (agent.Digest, bool) {
	d := rt.digestLoop()
	if rt.store == nil || d == "" {
		return agent.Digest{}, false
	}
	return readDigest(rt.store.KVGet, d)
}

func readDigest(get func(group, key string) (string, bool, error), loop string) (agent.Digest, bool) {
	v, ok, err := get(latestGroup, loop)
	if err != nil || !ok {
		return agent.Digest{}, false
	}
	var lo latestOutput
	if json.Unmarshal([]byte(v), &lo) != nil {
		return agent.Digest{}, false
	}
	return agent.Digest{Source: loop, Text: lo.Text, At: lo.At}, true
}

// resourcesStatusTool reports every machine's latest probe in full.
type resourcesStatusTool struct{ mon *resources.Monitor }

func (t *resourcesStatusTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "resources.status",
		Description: "The machines KARMAX may use — this host (self), the build host and the rest — each with role, how to reach it, " +
			"whether it is up and since when, cores, load and free memory and disk. Heavy work goes to a build host that is up, never self.",
		Parameters: json.RawMessage(`{"type":"object","properties":{}}`),
	}
}

func (t *resourcesStatusTool) Execute(_ context.Context, _ map[string]any) (tools.ToolResult, error) {
	if t.mon == nil {
		return tools.SuccessResult(map[string]any{"hosts": []any{}, "rule": resources.HeavyWorkRule}), nil
	}
	var hosts []map[string]any
	for _, s := range t.mon.Snapshot() {
		h := map[string]any{
			"name": s.Host.Name, "role": string(s.Host.Role), "ssh": s.Host.SSH, "notes": s.Host.Notes,
			"up": s.Up, "summary": s.Line(),
		}
		if !s.Checked.IsZero() {
			h["checked"] = s.Checked.Format(time.RFC3339)
			h["since"] = s.Since.Format(time.RFC3339)
		}
		if s.Up {
			h["cores"], h["load1"], h["mem_free_mb"] = s.Cores, s.Load1, s.MemFreeMB
			h["disk_free_mb"], h["disk_total_mb"] = s.DiskFreeMB, s.DiskTotalMB
		} else if s.Err != "" {
			h["last_error"] = s.Err
		}
		hosts = append(hosts, h)
	}
	return tools.SuccessResult(map[string]any{"hosts": hosts, "rule": resources.HeavyWorkRule}), nil
}
