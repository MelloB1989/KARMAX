package desk

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/target"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// leadUser is the OS user a lead runs as in these tests.
const leadUser = "fleet-lead"

// asLead is what stands before a command run as a session's user, where there is a timeout.
var asLead = strings.TrimPrefix(strings.Join(append((&Manager{}).sudoArgv("u"), ""), " "), "sudo -n -u u -H -- ")

// sudoShim is a fake sudo: it logs its argv, refuses any user but leadUser, and runs the command with that user's
// HOME and PATH (a login shell's -l is dropped, as the test's PATH would not survive /etc/profile).
func sudoShim(t *testing.T, home, bin, log string) string {
	t.Helper()
	shim := filepath.Join(t.TempDir(), "sudo")
	script := `#!/bin/sh
echo "$*" >> '` + log + `'
while [ $# -gt 0 ]; do
	case "$1" in
	--) shift; break ;;
	-u) [ "$2" = '` + leadUser + `' ] || { echo "sudo: not allowed" >&2; exit 1; }; shift 2 ;;
	*) shift ;;
	esac
done
export HOME='` + home + `' PATH='` + bin + `':/usr/bin:/bin USER='` + leadUser + `'
if [ "$1" = /bin/sh ] && [ "$2" = -lc ]; then shift 2; exec /bin/sh -c "$@"; fi
exec "$@"
`
	testexec.WriteScript(t, shim, script)
	return shim
}

// leadClaude is the lead user's claude: a session writes its file in $HOME/.claude/sessions; a relay (-p) logs who
// and where it ran, sends what it was given, and says SendMessage got through.
const leadClaude = `#!/bin/sh
if [ "$1" = -p ]; then
	echo "relay home=$HOME pwd=$PWD role=$FLEET_ROLE" >> "$HOME/relays"
	words=$(sed -n '/^<message-[A-Z2-7]*>$/,/^<\/message-/p' | sed -e '1d;$d' -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/$/\\n/' | tr -d '\n')
	printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"SendMessage","input":{"to":"lead-shop-peer","message":"%s"}}]}}\n' "$words"
	echo '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"{\"success\":true}"}]}}'
	exit 0
fi
if [ "$1" = agents ]; then
	printf '['; sep=
	for f in "$HOME"/.claude/sessions/*.json; do printf '%s' "$sep"; cat "$f"; sep=,; done
	echo ']'
	exit 0
fi
id=
while [ $# -gt 0 ]; do
	case "$1" in
	--session-id|--resume) id=$2; shift ;;
	esac
	shift
done
echo "tmux=${TMUX-none}" > "$HOME/env"
mkdir -p "$HOME/.claude/sessions"
printf '{"pid":%d,"sessionId":"%s","status":"idle","name":"lead-shop-peer"}\n' $$ "$id" > "$HOME/.claude/sessions/$$.json"
echo "lead claude $id"
exec sleep 600
`

// With a session of another OS user, every desk operation for it goes through sudo as that user, in their home: the
// pane's command, finding its Claude Code session, messaging it, and installing a skill for it.
func TestALeadOfItsOwnUserIsReachedOnlyAsThatUser(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	home, bin := t.TempDir(), t.TempDir()
	testexec.WriteScript(t, filepath.Join(bin, "claude"), leadClaude)
	log := filepath.Join(t.TempDir(), "sudo.log")
	d.Sudo = sudoShim(t, home, bin, log)
	var relayed []string
	d.Relay = func(_ context.Context, to, from, text string) error {
		relayed = append(relayed, "as the desk: "+to)
		return nil
	}
	d.RelayAs = func(ctx context.Context, user, to, from, text string) error {
		relayed = append(relayed, user+": "+to)
		return (&agent.Agent{Name: "desk", C: target.Container{}, User: user, Sudo: d.Sudo}).Relay(ctx, to, from, text)
	}
	dir := filepath.Join(d.home, "code", "api")
	s := d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: dir, Command: "claude", User: leadUser, Env: []string{"FLEET_TOKEN_FILE=/srv/leads/shop.token"}})

	var got fleetapi.DeskSession
	eventually(t, "the lead's session, found in its user's home", func() bool {
		got = d.list(5)[0]
		return got.Claude == s.Claude && strings.Contains(got.Text, "lead claude "+s.Claude)
	})
	if _, err := os.Stat(filepath.Join(d.ClaudeDir, "sessions")); err == nil {
		t.Fatal("the lead's session file is in the desk's own ~/.claude")
	}
	if b, _ := os.ReadFile(filepath.Join(home, "env")); strings.TrimSpace(string(b)) != "tmux=none" {
		t.Fatalf("the lead sees the desk's tmux server: %s", b)
	}

	if err := d.Tell(context.Background(), "lead-shop", "fleetd", "m2 is ready"); err != nil {
		t.Fatal(err)
	}
	if len(relayed) != 1 || relayed[0] != leadUser+": lead-shop-peer" {
		t.Fatalf("relayed %q", relayed)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "relays")); strings.TrimSpace(string(b)) != "relay home="+home+" pwd="+home+" role=relay" {
		t.Fatalf("the relay ran as %q", b)
	}

	if err := d.InstallSkill(context.Background(), leadUser, "fleet-lead", []byte("the manual\n")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(home, ".claude", "skills", "fleet-lead", "SKILL.md")); err != nil || string(b) != "the manual\n" {
		t.Fatalf("skill in the lead's home: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(d.ClaudeDir, "skills")); err == nil {
		t.Fatal("the lead's skill is in the desk's own ~/.claude")
	}

	b, _ := os.ReadFile(log)
	calls := strings.Split(strings.TrimSpace(string(b)), "\n")
	for _, want := range []string{"-n -u fleet-lead -H -- /bin/sh -lc cd '" + dir + "' && exec env -u TMUX -u TMUX_PANE 'FLEET_TOKEN_FILE=/srv/leads/shop.token' FLEET_DESK_SESSION='lead-shop' FLEET_DESK_WHO='" + d.whoFile("lead-shop", leadUser) + "' 'claude' --session-id " + s.Claude,
		"-n -u fleet-lead -H -- " + asLead + "/bin/sh -c " + userSessionsScript,
		"-n -u fleet-lead -H -- env FLEET_ROLE=relay sh -c cd && exec \"$@\" sh claude -p",
		"-n -u fleet-lead -H -- " + asLead + "/bin/sh -c " + installSkillScript + " sh fleet-lead"} {
		found := false
		for _, c := range calls {
			found = found || strings.HasPrefix(c, want)
		}
		if !found {
			t.Errorf("no sudo call %q in:\n%s", want, b)
		}
	}
	for _, c := range calls {
		if !strings.HasPrefix(c, "-n -u fleet-lead -H -- ") {
			t.Errorf("a sudo call not as the lead with its home and no prompt: %q", c)
		}
	}
}
