package comms

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"sync"
	"time"

	"go.uber.org/zap"
)

// A claim in the send ledger belongs to one run of a process. While the run
// lives its claims are its own business; when it is gone, a claim it left
// before the provider was called is free at once, and one it left while the
// provider was being called is an unknown outcome.

// runsGroup holds one entry per live run, renewed while it runs.
const runsGroup = "comms.runs"

const (
	// runBeat is how often a run renews its entry; runLapse is how long the
	// entry lives unrenewed: three beats, a margin for a slow store or a
	// clock that moves.
	runBeat  = 20 * time.Second
	runLapse = 3 * runBeat
	// sweepEvery is how often the ledger is swept for unknown outcomes to
	// tell the operator of.
	sweepEvery = 5 * time.Minute
)

// runInfo is what a run's entry says of it.
type runInfo struct {
	Host string
	PID  int
}

// run is this process's run of the manager.
type run struct {
	once sync.Once
	id   string
	host string
}

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// runID is the manager's run, started on first use: its entry is written and
// renewed, and the ledger swept, until the process ends.
func (m *Manager) runID() string {
	m.run.once.Do(func() {
		m.run.id = newID()
		m.run.host, _ = os.Hostname()
		m.beat()
		go func() {
			beat, sweep := time.NewTicker(runBeat), time.NewTicker(sweepEvery)
			for {
				select {
				case <-beat.C:
					m.beat()
				case <-sweep.C:
					m.SweepUnknown()
				}
			}
		}()
	})
	return m.run.id
}

func (m *Manager) beat() {
	raw, _ := json.Marshal(runInfo{Host: m.run.host, PID: os.Getpid()})
	if err := m.store.KVSet(runsGroup, m.run.id, string(raw), runLapse); err != nil {
		m.log.Warn("could not renew this run's entry in the send ledger", zap.Error(err))
	}
}

// runAlive reports whether the run that owns a claim is still running: its
// entry is renewed, and, on this host, its process exists.
func (m *Manager) runAlive(id string) bool {
	if id == "" {
		return false
	}
	if id == m.runID() {
		return true
	}
	raw, found, err := m.store.KVGet(runsGroup, id)
	if err != nil {
		return true // cannot tell: never take a live run's claim
	}
	if !found {
		return false
	}
	var r runInfo
	if json.Unmarshal([]byte(raw), &r) != nil {
		return true
	}
	if r.Host == m.run.host && r.PID > 0 && r.PID != os.Getpid() {
		if !processExists(r.PID) {
			return false // a restart on this host: the old process is gone
		}
	}
	return true
}
