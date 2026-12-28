package desk

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// sentLog is what fleetd itself gave to desk sessions, and from whom: a
// message of a transcript has a writer only when it is found here, whatever
// its text says. On disk it is one JSON line per change; no text is in it.
type sentLog struct {
	mu     sync.Mutex
	loaded bool
	by     map[string][]*sentMsg // by sum
}

type sentMsg struct {
	Sum string      `json:"sum"`
	At  time.Time   `json:"at"`
	By  *who.Person `json:"by,omitempty"`
	// Msg is the transcript's message that it became: it is no other's.
	Msg string `json:"msg,omitempty"`
	// Not is a message that did not go out.
	Not bool `json:"not,omitempty"`
}

const (
	// sentKept is how many messages are remembered.
	sentKept = 20_000
	// sentWait is how long a message may wait for a turn to end before the transcript has it.
	sentWait = 6 * time.Hour
)

func (m *Manager) sentFile() string { return filepath.Join(filepath.Dir(m.State), "desk-sent.jsonl") }

// sumOf is a message as a transcript is searched for it: its spaces may have changed.
func sumOf(text string) string {
	sum := sha256.Sum256([]byte(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, text)))
	return hex.EncodeToString(sum[:])
}

// loadSent reads the file once, and cuts it when it has grown. The caller holds sent.mu.
func (m *Manager) loadSent() {
	l := &m.sent
	if l.loaded {
		return
	}
	l.loaded, l.by = true, map[string][]*sentMsg{}
	b, err := os.ReadFile(m.sentFile())
	if err != nil {
		return
	}
	var all []*sentMsg
	lines := 0
	for sc := bufio.NewScanner(bytes.NewReader(b)); sc.Scan(); lines++ {
		x := &sentMsg{}
		if json.Unmarshal(sc.Bytes(), x) != nil || x.Sum == "" {
			continue
		}
		if i := slices.IndexFunc(l.by[x.Sum], func(y *sentMsg) bool { return y.At.Equal(x.At) }); i >= 0 {
			y := l.by[x.Sum][i]
			y.Msg, y.Not = x.Msg, x.Not
			continue
		}
		all = append(all, x)
		l.by[x.Sum] = append(l.by[x.Sum], x)
	}
	if lines <= 2*sentKept {
		return
	}
	all = all[max(0, len(all)-sentKept):]
	l.by = map[string][]*sentMsg{}
	var out bytes.Buffer
	for _, x := range all {
		l.by[x.Sum] = append(l.by[x.Sum], x)
		line, _ := json.Marshal(x)
		out.Write(append(line, '\n'))
	}
	tmp := m.sentFile() + ".new"
	if err = os.WriteFile(tmp, out.Bytes(), 0o600); err == nil {
		err = os.Rename(tmp, m.sentFile())
	}
	if err != nil {
		m.logf("what was sent: %v", err)
	}
}

// noteSent files one change. The caller holds sent.mu.
func (m *Manager) noteSent(x *sentMsg) {
	line, err := json.Marshal(x)
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(m.sentFile(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, err = f.Write(append(line, '\n'))
			if e := f.Close(); err == nil {
				err = e
			}
		}
	}
	if err != nil {
		m.logf("what was sent: %v", err)
	}
}

// sends files a message that fleetd is about to give a session; not takes it back when it did not go.
func (m *Manager) sends(text string) (not func()) {
	by, _ := who.Read(text)
	if by == nil {
		return func() {}
	}
	m.sent.mu.Lock()
	defer m.sent.mu.Unlock()
	m.loadSent()
	x := &sentMsg{Sum: sumOf(text), At: time.Now().UTC(), By: by}
	m.sent.by[x.Sum] = append(m.sent.by[x.Sum], x)
	m.noteSent(x)
	return func() {
		m.sent.mu.Lock()
		defer m.sent.mu.Unlock()
		x.Not = true
		m.noteSent(x)
	}
}

// Wrote is who wrote a message of a transcript: id is the message's own
// there. nil when fleetd did not send it, as when it was typed: the same
// words typed later are not the message again.
func (m *Manager) Wrote(id, text string, at time.Time) *who.Person {
	if !strings.HasPrefix(text, "From: ") {
		return nil
	}
	m.sent.mu.Lock()
	defer m.sent.mu.Unlock()
	m.loadSent()
	xs := m.sent.by[sumOf(text)]
	for _, x := range xs {
		if x.Msg == id {
			return x.By
		}
	}
	for _, x := range xs {
		if wait := at.Sub(x.At); x.Msg == "" && !x.Not && wait > -5*time.Second && wait < sentWait {
			x.Msg = id
			m.noteSent(x)
			return x.By
		}
	}
	return nil
}
