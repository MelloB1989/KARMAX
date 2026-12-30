package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/notify"
	"github.com/MelloB1989/karmax/fleet/internal/sockowner"
	"github.com/MelloB1989/karmax/fleet/internal/term"
)

// Terminals (docs/FLEET-DESK-TERMINALS.md): a desk session that is not
// plainly Claude Code (fleetapi.IsTerminal) is a login shell of fleetd's
// account. Every route that starts, lists with its text, watches, types or
// pastes into, tells, chats with, renames or ends a desk session asks
// mayTerminal when the session is one. The decision stands on the
// session's kind, never on the route: else one could type into a terminal
// that somebody else opened.

// Ways a terminal is reached, as the record says them.
const (
	wayTailscale = "tailscale"
	wayLAN       = "lan"
	wayLocal     = "local"
)

// maxTerminalsPerDevice is how many terminals one device may have open at once.
const maxTerminalsPerDevice = 4

// terminalAsk is how often an open terminal asks again whether its caller
// still may: Tailscale's word on the device, its tag, the setting.
var terminalAsk = 10 * time.Second

// withTerminals is ops with fleet.yaml's desk.terminals.
type withTerminals struct {
	layer
	set *bool
	t   *terminals
}

// terminals is what the open terminals need between requests.
type terminals struct {
	mu   sync.Mutex
	open map[string]int // open terminal connections, by device
}

// WithTerminals is ops with fleet.yaml's desk.terminals: nil (absent) lets
// terminals be used over Tailscale and on the host itself, false on no
// route, true also over the local network. Without this layer it is nil.
func WithTerminals(ops Ops, set *bool) Ops {
	if d, ok := deskOf(ops).(interface{ NoTerminals() }); ok && set != nil && !*set {
		d.NoTerminals() // no shell after Claude Code either (desk.Manager)
	}
	return withTerminals{layer: layer{ops}, set: set, t: &terminals{open: map[string]int{}}}
}

func terminalsOf(ops Ops) withTerminals {
	w, ok := layerOf[withTerminals](ops)
	if !ok {
		return withTerminals{t: &terminals{open: map[string]int{}}}
	}
	return w
}

// errNoTerminals is every refusal while desk.terminals is false.
var errNoTerminals = forbidden{errors.New("terminals are off on this host (fleet.yaml desk.terminals: false)")}

// isTerminal is a session that only the terminal gate lets through. Its
// command decides, also for a desk that did not set its Kind, and so does
// the shell after Claude Code (Run "shell"); the desk sets Kind by its pane.
func isTerminal(s fleetapi.DeskSession) bool {
	// Run "shell" is the shell after the command at its prompt: the command's wrapper has gone. What runs in
	// front of a command that still holds its pane (a job of Claude Code's) is the desk's to judge (Kind).
	return s.Kind == fleetapi.DeskKindTerminal || fleetapi.IsTerminal(s.Command) || s.Run == fleetapi.RunShell
}

// ownerOfConn and ownUID are the system's word on a loopback connection's
// other end, and fleetd's own account (tests replace them).
var (
	ownerOfConn = sockowner.Owner
	ownUID      = os.Getuid
)

// mayTerminal is nil when r's caller may open, watch, type into or end a
// terminal now (spec C1, "Who gets in"):
//   - desk.terminals is not false;
//   - not a request from a web page;
//   - an admin device that Tailscale names, not shared in, not fleetd's own
//     machine; over the local network only when desk.terminals is true;
//   - or the operator's or the orchestrator's token on fleetd's own loopback
//     listener, from a connection the system says is fleetd's own account's
//     or root's. Where the system cannot say, the token counts as before
//     while the setting is absent, and not at all when it is true.
//
// Lead, agent, sandbox and console tokens, guests and groups never may.
func mayTerminal(r *http.Request, ops Ops) error {
	set := terminalsOf(ops).set
	if set != nil && !*set {
		return errNoTerminals
	}
	if crossSite(r) {
		return forbidden{errors.New("a request from a web page: no terminal for it")}
	}
	if c := callerOf(r); c != nil {
		switch {
		case c.Role != string(fleetapi.RoleAdmin):
			return forbidden{fmt.Errorf("terminals are for admin devices; %s is a %s", c.Login, cmpRole(c.Role))}
		case c.Shared:
			return forbidden{errors.New("terminals are for this tailnet's own admin devices, not one shared in")}
		case c.Own:
			return forbidden{errors.New("fleetd's own machine opens terminals with the operator's token on its loopback address")}
		case c.StableID == "":
			return forbidden{errors.New("Tailscale does not name this device")}
		case c.Via == wayLAN && (set == nil || !*set):
			return overTailscale{errors.New("terminals over the local network are off (fleet.yaml desk.terminals: true opens them); ask over Tailscale")}
		}
		return nil
	}
	if _, lead := leadOf(r); lead {
		return forbidden{errors.New("a project lead's token opens no terminal")}
	}
	if scopeOf(r) != full {
		return forbidden{fmt.Errorf("the %s token opens no terminal", cmpRole(string(scopeOf(r))))}
	}
	if l := listenerOf(r); l != "" && l != "api" {
		return forbidden{fmt.Errorf("no terminal on the %s listener", l)}
	}
	switch err := localProof(r); {
	case err == nil:
		return nil
	case errors.Is(err, sockowner.ErrNoOwner) && set == nil:
		return nil // as before: this system does not say whose a connection is (WSL1 lists none). ErrNotYet never is proof
	default:
		return forbidden{err}
	}
}

func cmpRole(s string) string {
	if s == "" {
		return "device without rights"
	}
	return s
}

// localProof is nil when r came over loopback from a program of fleetd's own
// account or root's, by the system's word (internal/sockowner): the token
// alone is not enough, as any account of the machine may have read it.
func localProof(r *http.Request) error {
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !remote.Addr().Unmap().IsLoopback() {
		return errors.New("the operator's token opens a terminal only on the host itself")
	}
	la, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	ta, ok := la.(*net.TCPAddr)
	if !ok {
		return errors.New("the operator's token opens a terminal only on the host itself")
	}
	uid, err := ownerOfConn(ta.AddrPort(), remote)
	switch {
	case errors.Is(err, sockowner.ErrNoOwner):
		return fmt.Errorf("this system does not say whose the connection is: %w", err)
	case errors.Is(err, sockowner.ErrNotYet): // gone already, or not listed: never proof
		return fmt.Errorf("the system lists no program at the other end of the connection (gone already?): %w", err)
	case err != nil:
		return fmt.Errorf("cannot tell whose the connection is: %v", err)
	case uid != 0 && uid != ownUID():
		return fmt.Errorf("the connection is another account's (uid %d), not fleetd's or root's", uid)
	}
	return nil
}

// terminalWay is how r reaches the host, as the record says it.
func terminalWay(r *http.Request) string {
	switch c := callerOf(r); {
	case c == nil:
		return wayLocal
	case c.Via == wayLAN:
		return wayLAN
	}
	return wayTailscale
}

// terminalDevice is the device r comes from: Tailscale's number, or "host".
func terminalDevice(r *http.Request) string {
	if c := callerOf(r); c != nil && c.StableID != "" {
		return c.StableID
	}
	return "host"
}

// deskSession is the desk's session by name, false when there is none.
func deskSession(ctx context.Context, d DeskOps, name string) (fleetapi.DeskSession, bool) {
	l, err := d.Changes(ctx, "", 0)
	if err != nil {
		return fleetapi.DeskSession{}, false
	}
	i := slices.IndexFunc(l.Sessions, func(s fleetapi.DeskSession) bool { return s.Name == name })
	if i < 0 {
		return fleetapi.DeskSession{}, false
	}
	return l.Sessions[i], true
}

// gateSession is mayTerminal for a request about the desk session name, nil
// for a session that is not a terminal. A terminal the caller may not use
// is answered as one that is not there: its name says nothing.
func gateSession(r *http.Request, ops Ops, d DeskOps, name string) error {
	s, ok := deskSession(r.Context(), d, name)
	if !ok {
		return nil
	}
	return mayTell(r, ops, name)(s)
}

// visibleSessions is l without the terminals that r may not see. A list
// that lacks them only because it was asked over the local network is
// refused with overTailscale instead: over Tailscale it is whole.
func visibleSessions(r *http.Request, ops Ops, l fleetapi.DeskList) (fleetapi.DeskList, error) {
	if !slices.ContainsFunc(l.Sessions, isTerminal) {
		return l, nil
	}
	switch err := mayTerminal(r, ops); {
	case err == nil:
		return l, nil
	case isOverTailscale(err):
		return fleetapi.DeskList{}, err
	}
	l.Sessions = slices.DeleteFunc(slices.Clone(l.Sessions), isTerminal)
	return l, nil
}

// overTailscale is a refusal of the local network that Tailscale would not
// give: the answer is 403 with "use": "tailscale" (fleetapi.UseTailscale),
// and nothing was done, so a client sends the same request over Tailscale.
type overTailscale struct{ error }

func isOverTailscale(err error) bool { var o overTailscale; return errors.As(err, &o) }

// held takes one of a device's open terminals; release gives it back.
func (t *terminals) held(device string) (release func(), err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.open[device] >= maxTerminalsPerDevice {
		return nil, tooMany{fmt.Errorf("this device has %d terminals open, the most there may be: close one", maxTerminalsPerDevice)}
	}
	t.open[device]++
	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.open[device]--; t.open[device] <= 0 {
				delete(t.open, device)
			}
		})
	}, nil
}

// recordTerminal records a terminal's opening, a join, a leave or its end:
// who, which device, which way, when and how. Never what was typed or shown.
func recordTerminal(r *http.Request, ops Ops, ev term.Event) {
	ev.Who, ev.Device, ev.Way, ev.At = holderName(me(r)), terminalDevice(r), terminalWay(r), time.Now().UTC()
	ops.RecordTerm(ev)
}

// firstFrom tells the operator's devices that a device opened a terminal
// for the first time; the notice's key makes it once a device.
func firstFrom(r *http.Request, ops Ops) {
	n := notifierOf(ops)
	if n == nil || n.groups == nil {
		return
	}
	device, way := terminalDevice(r), terminalWay(r)
	title := "A terminal was opened from a device for the first time"
	body := fmt.Sprintf("%s, by %s", holderName(me(r)), map[string]string{wayLocal: "the host itself", wayLAN: "the local network", wayTailscale: "Tailscale"}[way])
	go func() {
		all, err := n.people()
		if err != nil {
			return
		}
		var logins []string
		for login, k := range all {
			if k.any(ofAdmin) {
				logins = append(logins, login)
			}
		}
		slices.Sort(logins)
		_ = n.svc.Notify(logins, notify.Note{Kind: fleetapi.NotifyChange, Title: title, Body: body, Key: terminalKeys + device})
	}()
}

// terminalKeys begins the key of a first terminal's notice; admins alone read it.
const terminalKeys = "terminal:"

// isTerminalNotice is such a notice.
func isTerminalNotice(key string) bool { return strings.HasPrefix(key, terminalKeys) }

// whileTerminal is ctx for as long as r's caller may use a terminal: the
// gate is asked again every terminalAsk, and at once when rights change.
func whileTerminal(ctx context.Context, r *http.Request, ops Ops) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		t := time.NewTicker(terminalAsk)
		defer t.Stop()
		for {
			renewed := standingOf(r).renewal()
			select {
			case <-ctx.Done():
				return
			case <-renewed:
			case <-t.C:
			}
			// Asked though nobody's rights changed: Tailscale may no longer name the device.
			if st := standingOf(r); st != nil && st.still != nil {
				if err := st.still(); err != nil {
					cancel(lostRights{err})
					return
				}
			}
			if err := standingOf(r).readAgain(true); err != nil && !isUnreadable(err) {
				cancel(err)
				return
			}
			if err := mayTerminal(r, ops); err != nil {
				cancel(lostRights{err})
				return
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

// mayTell is the gate as a tell asks it, of the very session that the name
// or label (asked) finds: a terminal only for a caller who may use one.
func mayTell(r *http.Request, ops Ops, asked string) func(fleetapi.DeskSession) error {
	return func(s fleetapi.DeskSession) error {
		if !isTerminal(s) {
			return nil
		}
		if err := mayTerminal(r, ops); err != nil {
			if err == errNoTerminals || isOverTailscale(err) {
				return err
			}
			return notFound{fmt.Errorf("no session %q", asked)}
		}
		return nil
	}
}

// gatedTeller is a desk whose Tell asks the gate of the session it finds,
// in the same step (desk.Manager.TellIf): a label cannot go round it.
type gatedTeller interface {
	TellIf(ctx context.Context, name, from, text string, may func(fleetapi.DeskSession) error) error
}

// tellGated tells the desk session that name (a name or a label) finds,
// behind the gate.
func tellGated(r *http.Request, ops Ops, d DeskOps, name, from, text string) error {
	may := mayTell(r, ops, name)
	if g, ok := d.(gatedTeller); ok {
		return g.TellIf(r.Context(), name, from, text, may)
	}
	// A desk that cannot ask in one step: every session the words may find
	// (its name, or a label no chat owns, as desk.Manager.Tell finds them).
	l, err := d.Changes(r.Context(), "", 0)
	if err != nil {
		return err
	}
	for _, s := range l.Sessions {
		if s.Name == name || s.Label != "" && s.Owner == "" && strings.EqualFold(s.Label, name) {
			if err := may(s); err != nil {
				return err
			}
		}
	}
	return d.Tell(r.Context(), name, from, text)
}

// claudeHolds is a desk that checks, cheaply enough for every key, that a
// session is still the Claude Code it was started as (desk.Manager).
type claudeHolds interface {
	ClaudeHolds(ctx context.Context, name string) (func() error, error)
}

// noTerminalAsk is how long whileNoTerminal waits at most between looks
// at the desk when nothing changes.
var noTerminalAsk = 5 * time.Second

// claudeKeys is a desk that types a caller's keys into a Claude Code
// session's one pane round any tmux client (desk.Manager.ClaudeKeys).
type claudeKeys interface {
	ClaudeKeys(ctx context.Context, name string) (func([]byte) error, error)
}

// whileNoTerminal keeps an open connection to desk session name, by a
// caller who may not use terminals, from going on once the session is one:
// a Claude Code session whose Claude Code ended, and whose shell holds the
// pane. ctx ends when the desk shows the change. With typing, send is how
// their keys go: asked of the pane before each write, then written into the
// pane that was checked, round the tmux client (claudeKeys), so that none of
// tmux's own keys act and nothing reaches a shell; a desk that cannot do so
// is refused. A caller who may use terminals is not asked for any of it.
func whileNoTerminal(ctx context.Context, r *http.Request, ops Ops, d DeskOps, name string, typing bool) (_ context.Context, cancel context.CancelCauseFunc, send func([]byte) error, _ error) {
	refused := func(err error) error {
		why := mayTerminal(r, ops)
		if why == nil {
			why = errors.New("a terminal")
		}
		if errors.Is(err, desk.ErrOtherPanes) {
			return lostRights{fmt.Errorf("%s has another window or pane than its Claude Code's: %w", name, why)}
		}
		return lostRights{fmt.Errorf("Claude Code has ended in %s and a shell holds it now: %w", name, why)}
	}
	keys := func() error {
		if s, ok := deskSession(ctx, d, name); ok && isTerminal(s) {
			return refused(nil)
		}
		return nil
	}
	if h, ok := d.(claudeHolds); ok {
		holds, err := h.ClaudeHolds(ctx, name)
		if err != nil {
			return nil, nil, nil, refused(err)
		}
		keys = func() error {
			if err := holds(); err != nil {
				return refused(err)
			}
			return nil
		}
	}
	var into func([]byte) error
	if typing {
		k, ok := d.(claudeKeys)
		if !ok {
			return nil, nil, nil, errors.New("this desk cannot type round tmux: no typing without the right to terminals")
		}
		var err error
		if into, err = k.ClaudeKeys(ctx, name); err != nil {
			return nil, nil, nil, refused(err)
		}
	}
	ctx, cancel = context.WithCancelCause(ctx)
	if typing {
		send = func(b []byte) error {
			err := keys()
			if b = tmuxsOwn(b); err == nil && len(b) > 0 {
				if err = into(b); err != nil {
					err = refused(err)
				}
			}
			if err != nil {
				cancel(err)
			}
			return err
		}
	}
	go func() {
		since := ""
		for {
			l, err := d.Changes(ctx, since, noTerminalAsk)
			if ctx.Err() != nil {
				return
			}
			i := slices.IndexFunc(l.Sessions, func(s fleetapi.DeskSession) bool { return s.Name == name })
			if err == nil && i >= 0 && isTerminal(l.Sessions[i]) {
				cancel(refused(nil))
				return
			}
			if err := keys(); err != nil {
				cancel(err)
				return
			}
			if err != nil || l.Version == "" || l.Version == since { // a desk that does not wait
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
			}
			since = l.Version
		}
	}()
	return ctx, cancel, send, nil
}

// tmuxsOwn is b without what the caller's terminal sends for the tmux client
// rather than for the program in the pane: its mouse (SGR and X10), focus
// events, and its answers to the client's questions (CSI with a private
// marker ? > = <, OSC and DCS strings). Typed round the client
// (whileNoTerminal), these would reach Claude Code as keys. A sequence cut
// at the end of b is dropped with it; a lone ESC (the Escape key) stays.
func tmuxsOwn(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); {
		if b[i] != 0x1b || i+1 >= len(b) {
			out = append(out, b[i])
			i++
			continue
		}
		switch b[i+1] {
		case '[':
			j := i + 2
			if j < len(b) && b[j] == 'M' { // X10 mouse: three bytes follow
				i = min(j+4, len(b))
				continue
			}
			if j < len(b) && (b[j] == 'I' || b[j] == 'O') { // focus in, out
				i = j + 1
				continue
			}
			private := j < len(b) && strings.IndexByte("?>=<", b[j]) >= 0
			for j < len(b) && (b[j] < 0x40 || b[j] > 0x7e) { // parameters and intermediates
				j++
			}
			if private || j >= len(b) {
				i = min(j+1, len(b))
				continue
			}
			out = append(out, b[i:j+1]...)
			i = j + 1
		case ']', 'P', '_', '^': // OSC, DCS, APC, PM: up to BEL or ST
			j := i + 2
			for j < len(b) && b[j] != 0x07 && !(b[j] == 0x1b && j+1 < len(b) && b[j+1] == '\\') {
				j++
			}
			switch {
			case j >= len(b):
				i = j
			case b[j] == 0x07:
				i = j + 1
			default:
				i = j + 2
			}
		default:
			out = append(out, b[i])
			i++
		}
	}
	return out
}
