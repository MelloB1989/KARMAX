package hosts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// TailscaleCLI is the tailscale command: FLEETCTL_TAILSCALE_CLI names it
// ("off" none); unset, tailnet.FindCLI looks.
func TailscaleCLI() (string, error) {
	switch v := os.Getenv("FLEETCTL_TAILSCALE_CLI"); v {
	case "off":
		return "", tailnet.ErrNoCLI
	case "":
		return tailnet.FindCLI()
	default:
		return v, nil
	}
}

// cliName is cli as a person would type it.
func cliName(cli string) string {
	if p, err := exec.LookPath("tailscale"); err == nil && p == cli {
		return "tailscale"
	}
	return cli
}

// MatchProfile is the Tailscale account to switch to for f: the one it was
// last seen on (byID), else the one that shows its tailnet.
func MatchProfile(ps []tailnet.Profile, f Fleet, cmd string) (p tailnet.Profile, byID bool, err error) {
	var on []tailnet.Profile
	var here, lists []string
	for _, p := range ps {
		if f.Profile != "" && p.ID == f.Profile {
			return p, true, nil
		}
		if p.On(f.Tailnet) {
			on, here = append(on, p), append(here, p.ID+" "+p.Account)
		}
		lists = append(lists, p.ID+" "+p.Tailnet)
	}
	switch {
	case len(on) == 1:
		return on[0], false, nil
	case len(on) > 1:
		return tailnet.Profile{}, false, fmt.Errorf("several Tailscale accounts here are on tailnet %s (%s): run %s switch <ID> with the one you want", f.Tailnet, strings.Join(here, ", "), cmd)
	case len(lists) == 0:
		lists = []string{"none"}
	}
	return tailnet.Profile{}, false, fmt.Errorf("no Tailscale account here shows tailnet %s (it lists %s): run %s switch <ID> of its account, or %s login to add it; fleetctl remembers the account once you are on it",
		f.Tailnet, strings.Join(lists, ", "), cmd, cmd)
}

// How long a switch waits for the new fleet, how often it looks, and how long one tailscale run may take.
var (
	SwitchWait = 30 * time.Second
	SwitchPoll = 250 * time.Millisecond
	cliWait    = 15 * time.Second
)

// fleetAt is where fleetctl is now: a tailnet and its fleetd, "" for what is not known.
type fleetAt func(ctx context.Context) (tailnet, base string)

// TailscaledAt is the tailnet tailscaled says, and the fleet saved for it.
func TailscaledAt(ts tailnet.Statuser) fleetAt {
	return func(ctx context.Context) (string, string) {
		st, err := UpStatus(ctx, ts, false)
		if err != nil {
			return "", ""
		}
		f, _ := FleetOn(st.Tailnet)
		return st.Tailnet, f.URL
	}
}

// Where a switch ended up instead.
var (
	errNotMoved  = errors.New("Tailscale did not move")
	errElsewhere = errors.New("Tailscale moved elsewhere")
)

type switchError struct {
	kind error
	msg  string
}

func (e *switchError) Error() string { return e.msg }

func (e *switchError) Unwrap() error { return e.kind }

// awaitFleet waits until fleetctl is on to, from from, and its fleetd says who this is.
func awaitFleet(ctx context.Context, to Fleet, from string, at fleetAt) (Who, error) {
	wctx, cancel := context.WithTimeout(ctx, SwitchWait)
	defer cancel()
	on, last := "", errors.New("no answer")
	for {
		tn, base := at(wctx)
		if wctx.Err() == nil {
			on = tn
		}
		switch {
		case tn == to.Tailnet && base != "":
			pctx, stop := context.WithTimeout(wctx, 3*time.Second)
			who, err := ProbeWhoami(pctx, base)
			stop()
			if err == nil {
				return who, nil
			}
			if wctx.Err() == nil {
				last = err
			}
		case tn == "" || tn == to.Tailnet || tn == from:
		default:
			return Who{}, &switchError{errElsewhere, fmt.Sprintf("Tailscale moved to tailnet %s, not %s: something else switched it; fleetctl follows where it is", tn, to.Tailnet)}
		}
		select {
		case <-time.After(SwitchPoll):
			continue
		case <-wctx.Done():
		}
		switch {
		case ctx.Err() != nil:
			return Who{}, ctx.Err()
		case on == to.Tailnet:
			return Who{}, fmt.Errorf("on tailnet %s, but its fleetd (%s) did not answer in %s: %w", to.Tailnet, to.URL, SwitchWait, last)
		}
		where := "it is not up"
		if on != "" {
			where = "it is on " + on
		}
		return Who{}, &switchError{errNotMoved, fmt.Sprintf("Tailscale did not move to tailnet %s in %s (%s)", to.Tailnet, SwitchWait, where)}
	}
}

// accounts is Tailscale's, through tailscaled itself or the tailscale command.
type accounts struct {
	api *tailnet.Local // nil: the command alone
	cli string         // "" when there is none
	cmd string         // the command as a person would type it
	ps  []tailnet.Profile
}

// listAccounts asks tailscaled, which knows each account's tailnet by all its names, else the command.
func listAccounts(ctx context.Context, ts tailnet.Statuser, to string) (accounts, error) {
	a := accounts{cmd: "tailscale"}
	cli, cerr := TailscaleCLI()
	if cerr == nil {
		a.cli, a.cmd = cli, cliName(cli)
	}
	ctx, cancel := context.WithTimeout(ctx, cliWait)
	defer cancel()
	var err error
	if l, ok := ts.(*tailnet.Local); ok {
		if a.ps, err = l.Profiles(ctx); err == nil {
			a.api = l
			return a, nil
		}
	}
	if cerr != nil {
		return a, fmt.Errorf("no tailscale command here: pick tailnet %s in the Tailscale app's account menu (fleetctl follows), or install the CLI and run tailscale switch --list", to)
	}
	if a.ps, err = tailnet.Profiles(ctx, cli); err != nil {
		return a, fmt.Errorf("could not list Tailscale's accounts (%w): run %s switch --list, then %s switch <ID> of tailnet %s's row", err, a.cmd, a.cmd, to)
	}
	return a, nil
}

func (a accounts) use(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, cliWait)
	defer cancel()
	if a.api != nil {
		err := a.api.SwitchProfile(ctx, id)
		if err == nil || a.cli == "" {
			return err
		}
	}
	return tailnet.Switch(ctx, a.cli, id)
}

// OnNow is the tailnet ts says this machine is on, "" when it does not.
func OnNow(ctx context.Context, ts tailnet.Statuser) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := UpStatus(ctx, ts, false)
	if err != nil {
		return ""
	}
	return st.Tailnet
}

// SwitchFleet asks Tailscale to move to to's account, and waits until at is
// there and its fleetd answers. fence, when not nil, runs just before the
// move: it stops all that is sent to the old fleet. Its error says what to run.
func SwitchFleet(ctx context.Context, ts tailnet.Statuser, to Fleet, at fleetAt, fence func()) (Who, error) {
	from := OnNow(ctx, ts)
	if from == to.Tailnet {
		return awaitFleet(ctx, to, from, at)
	}
	acc, err := listAccounts(ctx, ts, to.Tailnet)
	if err != nil {
		return Who{}, err
	}
	if from != "" && OnNow(ctx, ts) == from { // else the account in use may be another tailnet's
		for _, p := range acc.ps {
			if f, ok := FleetOn(from); ok && p.Current && p.ID != f.Profile {
				_ = EditFleet(from, func(f *Fleet) { f.Profile = p.ID })
			}
		}
	}
	p, byID, err := MatchProfile(acc.ps, to, acc.cmd)
	if err != nil {
		return Who{}, err
	}
	if fence != nil {
		fence()
	}
	if err := acc.use(ctx, p.ID); err != nil {
		return Who{}, fmt.Errorf("tailscale switch failed (%w): run %s switch %s", err, acc.cmd, p.ID)
	}
	who, err := awaitFleet(ctx, to, from, at)
	if byID && (errors.Is(err, errElsewhere) || errors.Is(err, errNotMoved)) {
		_ = EditFleet(to.Tailnet, func(f *Fleet) { f.Profile = "" })
	}
	if errors.Is(err, errNotMoved) {
		return who, fmt.Errorf("%w: run %s switch %s, or pick it in the Tailscale app", err, acc.cmd, p.ID)
	}
	if err != nil {
		return who, err
	}
	SaveLast(to.Tailnet)
	return who, EditFleet(to.Tailnet, func(f *Fleet) { f.Profile, f.Reached = p.ID, time.Now() })
}
