package tailnet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"
)

// Profile is a Tailscale account this machine is logged in to.
type Profile struct {
	ID      string // what `tailscale switch` takes, e.g. a1a1
	Tailnet string // as the CLI shows it: the tailnet's display name, else its domain
	Account string // the login, without the current marker
	Current bool   // the account in use
}

// ErrNoCLI is a machine with no tailscale command.
var ErrNoCLI = errors.New("no tailscale command found")

// Where the CLI is looked for (tests replace them).
var (
	cliGOOS   = runtime.GOOS
	macAppCLI = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
)

// FindCLI is the tailscale command: PATH's, else the macOS app's own.
func FindCLI() (string, error) {
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p, nil
	}
	if cliGOOS == "darwin" && fileExists(macAppCLI) {
		return macAppCLI, nil
	}
	return "", ErrNoCLI
}

// Profiles is every account this machine can switch to.
func Profiles(ctx context.Context, cli string) ([]Profile, error) {
	if out, err := runCLI(ctx, cli, "switch", "--list", "--json"); err == nil {
		var rows []struct {
			ID, Tailnet, Account string
			Selected             bool
		}
		if json.Unmarshal(out, &rows) == nil && rows != nil {
			ps := make([]Profile, 0, len(rows))
			for _, r := range rows {
				ps = append(ps, Profile{ID: r.ID, Tailnet: r.Tailnet, Account: r.Account, Current: r.Selected})
			}
			return ps, nil
		}
	}
	out, err := runCLI(ctx, cli, "switch", "--list") // an older CLI has no --json
	if err != nil {
		return nil, fmt.Errorf("tailscale switch --list: %w", err)
	}
	return ParseProfiles(string(out))
}

// runCLI is cli's stdout; its error carries what it said on stderr.
func runCLI(ctx context.Context, cli string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, cli, args...)
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	return out, saidBy(err, stderr.String())
}

func saidBy(err error, said string) error {
	if said = strings.TrimSpace(said); err != nil && said != "" {
		return fmt.Errorf("%w: %s", err, said)
	}
	return err
}

// Switch moves this machine to the account id.
func Switch(ctx context.Context, cli, id string) error {
	cmd := exec.CommandContext(ctx, cli, "switch", id)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	return saidBy(err, string(out))
}

var gap = regexp.MustCompile(`\s{2,}`)

// ParseProfiles reads the table `tailscale switch --list` prints, whose columns align in runes.
func ParseProfiles(out string) ([]Profile, error) {
	var lines []string
	for l := range strings.SplitSeq(out, "\n") {
		if l = strings.TrimRight(l, "\r"); strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return nil, errors.New("tailscale switch --list printed nothing")
	}
	head := []rune(lines[0])
	var starts []int
	for i, r := range head {
		if !unicode.IsSpace(r) && (i == 0 || i >= 2 && unicode.IsSpace(head[i-1]) && unicode.IsSpace(head[i-2])) {
			starts = append(starts, i)
		}
	}
	cut := func(row []rune, i int) string {
		end := len(row)
		if i+1 < len(starts) {
			end = min(end, starts[i+1])
		}
		if starts[i] >= end {
			return ""
		}
		return strings.TrimSpace(string(row[starts[i]:end]))
	}
	cols := map[string]int{}
	for i := range starts {
		cols[strings.ToLower(cut(head, i))] = i
	}
	id, okID := cols["id"]
	tn, okTn := cols["tailnet"]
	acct, okAcct := cols["account"]
	if !okID || !okTn || !okAcct {
		return nil, fmt.Errorf("not the table: %s", strings.TrimSpace(lines[0]))
	}
	ps := []Profile{}
	for _, l := range lines[1:] {
		row := []rune(l)
		cells := []string{cut(row, id), cut(row, tn), cut(row, acct)}
		if cells[0] == "" || cells[2] == "" {
			f := gap.Split(strings.TrimSpace(l), -1)
			for i, col := range []int{id, tn, acct} {
				cells[i] = ""
				if col < len(f) {
					cells[i] = f[col]
				}
			}
		}
		cur := false
		for i, c := range cells {
			if s, ok := strings.CutSuffix(c, "*"); ok {
				cells[i], cur = strings.TrimSpace(s), true
			}
		}
		ps = append(ps, Profile{ID: cells[0], Tailnet: cells[1], Account: cells[2], Current: cur})
	}
	return ps, nil
}
