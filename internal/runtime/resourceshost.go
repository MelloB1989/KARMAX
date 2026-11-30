package runtime

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/resources"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// newResourceMonitor builds the monitor for the configured hosts. Probes run
// over ssh in batch mode; the self host is probed in place.
func newResourceMonitor(rc config.ResourcesConfig) *resources.Monitor {
	hosts := make([]resources.Host, 0, len(rc.Hosts))
	for _, h := range rc.Hosts {
		hosts = append(hosts, resources.Host{
			Name: strings.TrimSpace(h.Name), SSH: strings.TrimSpace(h.SSH),
			Role: resources.Role(h.Role), Notes: strings.TrimSpace(h.Notes),
		})
	}
	return resources.NewMonitor(hosts, resources.ExecRunner{}, durationSetting(rc.Timeout))
}

// registerResources starts the loops that probe the hosts and watch this
// machine's disk.
func (rt *KarmaxRuntime) registerResources() {
	if rt.resources == nil {
		return
	}
	rc := rt.cfg.Resources
	every := rc.Every
	if durationSetting(every) <= 0 {
		every = "5m"
	}
	mon := rt.resources
	loopkit.Register(loopkit.Loop{
		Name:        "resource-monitor",
		Description: "Probes the machines KARMAX may use (reachable, cores, load, free memory and disk) for every turn's context. A host that is off is shown down; it never pages.",
		Schedule:    loopkit.Every(every),
		Run: func(ctx context.Context, k loopkit.Kit) error {
			if changed := mon.Tick(ctx); len(changed) > 0 {
				for _, s := range mon.Snapshot() {
					for _, name := range changed {
						if s.Host.Name == name {
							k.Logf("resource-monitor: %s", s.Line())
						}
					}
				}
				// Sessions read the brief as they start: keep it current.
				rt.refreshRootBrief()
			}
			return nil
		},
	})
	// One probe now rather than a blank first five minutes.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*resources.DefaultTimeout)
		defer cancel()
		mon.Tick(ctx)
		rt.refreshRootBrief()
	}()

	hw := rc.HostWatch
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
	w := &resources.Watch{
		StateDir:       rt.stateDir(),
		Home:           home,
		MinFreePercent: hw.MinFreePercent,
		MinFreeGB:      hw.MinFreeGB,
		Account:        mon.Self().Host.Name,
		Publish: func(e sources.Event) error {
			return rt.bus.Publish(e.BusEvent(agentID))
		},
	}
	if rt.store != nil {
		w.Get, w.Set = rt.store.KVGet, rt.store.KVSet
	}
	loopkit.Register(loopkit.Loop{
		Name:        "host-watch",
		Description: "Warns, at most once a day, before the disk KARMAX runs on fills, naming the largest directories to clean.",
		Schedule:    loopkit.Every(watchEvery),
		Run: func(ctx context.Context, k loopkit.Kit) error {
			fired, err := w.Check(ctx)
			if fired {
				k.Logf("host-watch: disk is low; the operator has been told")
			}
			return err
		},
	})
	rt.log.Info("resources registered", zap.Int("hosts", len(mon.Hosts())), zap.String("every", every), zap.String("host_watch_every", watchEvery))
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

// machinesBrief is the "Machines" section of what a session KARMAX starts is
// told: the heavy-work rule and each host, up or down.
func (rt *KarmaxRuntime) machinesBrief() string {
	if rt.resources == nil {
		return ""
	}
	return resources.SessionBrief(rt.resources.Snapshot())
}

// sessionGuard is the fixed rule every harness session's system prompt
// carries.
func (rt *KarmaxRuntime) sessionGuard() string {
	if rt.resources == nil {
		return "You run on KARMAX's own host, which is small. " + resources.HeavyWorkRule
	}
	return resources.GuardPrompt(rt.resources.Hosts())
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

func (rt *KarmaxRuntime) selfFacts() agent.SelfFacts {
	f := agent.SelfFacts{Rule: resources.HeavyWorkRule}
	if rt.resources != nil {
		f.Host = rt.resources.Self().Capacity()
		for _, s := range rt.resources.Others() {
			f.Resources = append(f.Resources, s.Line())
		}
	}
	for _, l := range rt.listLoopInfos() {
		if l.Enabled {
			f.Loops = append(f.Loops, l.Name)
		}
	}
	f.SecretGroups = resources.SecretGroups(expandHome(rt.cfg.Resources.SecretsDir))
	return f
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

// keepLatest records what a loop last remembered.
func (rt *KarmaxRuntime) keepLatest(loop, text string) {
	if rt == nil || rt.store == nil || strings.TrimSpace(loop) == "" || strings.TrimSpace(text) == "" {
		return
	}
	b, _ := json.Marshal(latestOutput{Text: text, At: time.Now()})
	if err := rt.store.KVSet(latestGroup, loop, string(b), latestTTL); err != nil {
		rt.log.Debug("could not keep a loop's latest output", zap.String("loop", loop), zap.Error(err))
	}
}

// latestDigest is the digest loop's latest output.
func (rt *KarmaxRuntime) latestDigest() (agent.Digest, bool) {
	if rt.store == nil {
		return agent.Digest{}, false
	}
	loop := strings.TrimSpace(rt.cfg.Resources.DigestLoop)
	if loop == "" {
		loop = "tech-news"
	}
	return readDigest(rt.store.KVGet, loop)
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
