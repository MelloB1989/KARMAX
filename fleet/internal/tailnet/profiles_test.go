package tailnet

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"text/tabwriter"
)

// table is what the CLI prints: its own tabwriter settings.
func table(rows ...[]string) string {
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 2, 2, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	tw.Flush()
	return b.String()
}

func TestParseProfiles(t *testing.T) {
	head := []string{"ID", "Tailnet", "Account"}
	for _, c := range []struct {
		name, out string
		want      []Profile
		err       string
	}{
		{"two accounts, the second in use", table(head, []string{"a1a1", "example-a.ts.net", "alice@example.com"}, []string{"b2b2", "example-b.ts.net", "alice@example.org*"}),
			[]Profile{{ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com"}, {ID: "b2b2", Tailnet: "example-b.ts.net", Account: "alice@example.org", Current: true}}, ""},
		{"a display name with a space", table(head, []string{"c3c3", "Example Org", "carol@example.com*"}),
			[]Profile{{ID: "c3c3", Tailnet: "Example Org", Account: "carol@example.com", Current: true}}, ""},
		{"letters past ASCII, aligned in runes", table(head, []string{"d4d4", "Exämple Co", "dave@example.com"}, []string{"a1a1", "example-a.ts.net", "alice@example.com"}),
			[]Profile{{ID: "d4d4", Tailnet: "Exämple Co", Account: "dave@example.com"}, {ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com"}}, ""},
		{"CRLF and blank lines", "\r\n" + strings.ReplaceAll(table(head, []string{"a1a1", "example-a.ts.net", "alice@example.com*"}), "\n", "\r\n") + "\r\n",
			[]Profile{{ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com", Current: true}}, ""},
		{"a column this parser does not know", table([]string{"ID", "Tailnet", "Account", "Nickname"}, []string{"a1a1", "example-a.ts.net", "alice@example.com*", "home"}),
			[]Profile{{ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com", Current: true}}, ""},
		{"header only: no accounts", table(head), []Profile{}, ""},
		{"not the table", "flag provided but not defined: -list\n", nil, "not the table"},
		{"nothing", "", nil, "printed nothing"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParseProfiles(c.out)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err %v, want %q", err, c.err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v, %v; want %+v", got, err, c.want)
			}
		})
	}
}

// fakeCLI is a tailscale command running script under sh; it logs each run's arguments, one line each.
func fakeCLI(t *testing.T, script string) (cli string, runs func() []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake tailscale is a sh script")
	}
	dir := t.TempDir()
	cli, log := filepath.Join(dir, "tailscale"), filepath.Join(dir, "calls")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\necho \"$*\" >> '"+log+"'\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return cli, func() []string {
		b, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

func TestProfilesPrefersJSON(t *testing.T) {
	cli, runs := fakeCLI(t, `[ "$*" = "switch --list --json" ] && echo '[{"id":"a1a1","nickname":"alice","tailnet":"example-a.ts.net","account":"alice@example.com","selected":true}]'`)
	got, err := Profiles(context.Background(), cli)
	if err != nil || !reflect.DeepEqual(got, []Profile{{ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com", Current: true}}) {
		t.Fatalf("%+v %v", got, err)
	}
	if r := runs(); !reflect.DeepEqual(r, []string{"switch --list --json"}) {
		t.Fatalf("ran %q", r)
	}
}

func TestProfilesFallsBackToTheTable(t *testing.T) { // an older CLI: --json is an unknown flag
	cli, runs := fakeCLI(t, `case "$*" in "switch --list --json") echo 'flag provided but not defined: -json' >&2; exit 2;; "switch --list") printf 'ID    Tailnet           Account\na1a1  example-a.ts.net  alice@example.com*\n';; esac`)
	got, err := Profiles(context.Background(), cli)
	if err != nil || !reflect.DeepEqual(got, []Profile{{ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com", Current: true}}) {
		t.Fatalf("%+v %v", got, err)
	}
	if r := runs(); !reflect.DeepEqual(r, []string{"switch --list --json", "switch --list"}) {
		t.Fatalf("ran %q", r)
	}
}

func TestProfilesSaysWhatTheCLISaid(t *testing.T) {
	cli, _ := fakeCLI(t, `echo 'Tailscale is stopped.' >&2; exit 1`)
	if _, err := Profiles(context.Background(), cli); err == nil || !strings.Contains(err.Error(), "Tailscale is stopped.") {
		t.Fatal(err)
	}
}

func TestSwitchRunsTheCLI(t *testing.T) {
	cli, runs := fakeCLI(t, `[ "$2" = b2b2 ] || { echo "No profile named \"$2\"" >&2; exit 1; }`)
	if err := Switch(context.Background(), cli, "b2b2"); err != nil || !reflect.DeepEqual(runs(), []string{"switch b2b2"}) {
		t.Fatalf("%v %q", err, runs())
	}
	if err := Switch(context.Background(), cli, "zzzz"); err == nil || !strings.Contains(err.Error(), `No profile named "zzzz"`) {
		t.Fatal(err)
	}
}

func TestFindCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no executable bit")
	}
	dir, empty := t.TempDir(), t.TempDir()
	cli := filepath.Join(dir, "tailscale")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldOS, oldApp := cliGOOS, macAppCLI
	t.Cleanup(func() { cliGOOS, macAppCLI = oldOS, oldApp })
	macAppCLI = filepath.Join(empty, "App")
	if err := os.WriteFile(macAppCLI, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, path, goos, want string }{
		{"on PATH", dir, "linux", cli},
		{"on PATH, before the app's", dir, "darwin", cli},
		{"the macOS app's", empty, "darwin", macAppCLI},
		{"none", empty, "linux", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("PATH", c.path)
			cliGOOS = c.goos
			got, err := FindCLI()
			if got != c.want || (c.want == "") != errors.Is(err, ErrNoCLI) {
				t.Fatalf("got %q %v, want %q", got, err, c.want)
			}
		})
	}
}
