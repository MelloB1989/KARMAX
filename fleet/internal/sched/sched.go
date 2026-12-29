// Package sched decides where agents' build, test and CI jobs run.
//
// Everything here is pure: placement, capacity alerts, reconciliation and the
// docker and rsync argv fleetd runs against a build host. fleetd owns the
// ledger and the exec; this package only decides, so every rule is testable
// without a host.
package sched

import (
	"regexp"
	"time"
)

// Host is a build host fleetd can place jobs on.
type Host struct {
	Name     string
	Exec     []string // docker CLI prefix, e.g. [docker --context build-1]
	CPU      float64  // 0 is untracked, as are MemMB and DiskMB
	MemMB    int64
	DiskMB   int64
	MaxJobs  int // jobs at once; 0 is unlimited
	Labels   map[string]string
	Disabled bool
	Until    time.Time // when the host goes away: a job that may run past it is not placed there; zero is never
}

// Ask is what a job needs from a host.
type Ask struct {
	CPU     float64
	MemMB   int64
	DiskMB  int64
	Timeout time.Duration
	Labels  map[string]string // a host must carry every one
}

// Job is one unit of work in the ledger.
type Job struct {
	ID       string
	Task     string
	Project  string // empty for a task without one: tools, upkeep
	Agent    string
	Kind     string // build|test|lint|ci|custom
	Ask      Ask
	Cmd      []string
	Env      []string      // names only, passed through from fleetd's environment; each must be in Config.EnvAllow
	Secrets  []string      // secret names, written to the env file by the caller
	Priority int           // higher runs first
	Usual    time.Duration // how long this job usually takes; 0 is unknown
	Queued   time.Time
	Started  time.Time
	Finished time.Time
	Host     string
	State    string
	ExitCode int
}

const (
	Queued    = "queued"
	Placing   = "placing"
	Running   = "running"
	Done      = "done"
	Failed    = "failed"
	Cancelled = "cancelled"
	Timeout   = "timeout"
	Orphaned  = "orphaned"
)

const (
	KindBuild  = "build"
	KindTest   = "test"
	KindLint   = "lint"
	KindCI     = "ci"
	KindCustom = "custom"
)

// Container labels every job container carries.
const (
	LabelJob   = "fleet.job"
	LabelTask  = "fleet.task"
	LabelAgent = "fleet.agent"
	LabelOwner = "fleet.owner"
)

// Active reports whether a job holds, or is about to hold, a host's resources.
func (j Job) Active() bool { return j.State == Placing || j.State == Running }

// Config tunes the scheduler; the zero value is usable.
type Config struct {
	Overcommit  float64       // share of a host's CPU and memory that may be reserved; 0 means 1.0
	MaxPerTask  int           // concurrent jobs per task; 0 is unlimited
	MaxPerAgent int           // concurrent jobs per agent; 0 is unlimited
	AgingStep   time.Duration // a queued job gains one priority per step; 0 means 5m
	StarveAfter time.Duration // a job waiting this long gets a host kept for it; 0 means 30m
	StuckAfter  time.Duration // queue wait that raises a capacity alert; 0 means 10m
	PlaceGrace  time.Duration // a placing job with no container after this is lost; 0 means 10m
	OrphanAfter int           // consecutive reconcile ticks without a live container before a job is orphaned; 0 means 2

	Owner         string   // the fleetd that starts jobs, unique to it: Reconcile kills only its containers
	Image         string   // helper image for rsync, cache copies and cleanup on the host
	Network       string   // docker --network for jobs; empty leaves docker's default
	User          string   // uid[:gid] jobs and helpers run as
	JobRoot       string   // job dirs on the host; empty means /var/lib/fleet/jobs
	CacheRoot     string   // dependency cache on the host; empty means /var/lib/fleet/cache
	SecretDir     string   // tmpfs dir on the host for env files; empty means /dev/shm/fleet
	CacheHardlink bool     // save cache entries with hardlinks instead of reflinks; jobs always get their own copy
	EnvAllow      []string // env names a job may pass through from fleetd's environment
}

// OwnerOn is the owner label of a container this fleetd starts on a host; "" without an Owner.
func (c Config) OwnerOn(host string) string {
	if c.Owner == "" {
		return ""
	}
	return c.Owner + "/" + host
}

func (c Config) overcommit() float64 { return orF(c.Overcommit, 1.0) }
func (c Config) agingStep() time.Duration {
	return orD(c.AgingStep, 5*time.Minute)
}
func (c Config) starveAfter() time.Duration {
	return orD(c.StarveAfter, 30*time.Minute)
}
func (c Config) stuckAfter() time.Duration {
	return orD(c.StuckAfter, 10*time.Minute)
}
func (c Config) jobRoot() string   { return orS(c.JobRoot, "/var/lib/fleet/jobs") }
func (c Config) cacheRoot() string { return orS(c.CacheRoot, "/var/lib/fleet/cache") }
func (c Config) secretDir() string { return orS(c.SecretDir, "/dev/shm/fleet") }

func orF(v, d float64) float64 {
	if v <= 0 {
		return d
	}
	return v
}

func orD(v, d time.Duration) time.Duration {
	if v <= 0 {
		return d
	}
	return v
}

func orS(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// ValidID reports whether id is safe to use in a container name and a path.
func ValidID(id string) bool { return idRe.MatchString(id) }

func (c Config) placeGrace() time.Duration {
	return orD(c.PlaceGrace, 10*time.Minute)
}

func (c Config) orphanAfter() int {
	if c.OrphanAfter <= 0 {
		return 2
	}
	return c.OrphanAfter
}
