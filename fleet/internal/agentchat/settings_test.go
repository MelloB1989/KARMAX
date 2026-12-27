package agentchat

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/claudemodels"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

var someModels = []claudemodels.Model{
	{ID: "default", Resolved: "claude-big-2", Label: "Default"},
	{ID: "big", Resolved: "claude-big-2", Label: "Big", Efforts: []string{"low", "high", "max"}},
	{ID: "small", Resolved: "claude-small-1", Label: "Small", Efforts: []string{"low"}},
	{ID: "plain", Resolved: "claude-plain-1", Label: "Plain"},
}

func (h *poolHost) Models(context.Context) ([]claudemodels.Model, error) { return someModels, nil }

// mayAll is an entry that names models and efforts, as the server reads one.
func mayAll(models, efforts []string) func(Chat, []claudemodels.Model) *fleetapi.ChatMay {
	return func(_ Chat, known []claudemodels.Model) *fleetapi.ChatMay {
		var out fleetapi.ChatMay
		for _, k := range known {
			if slices.ContainsFunc(models, k.Is) {
				x := fleetapi.ChatMayModel{ChatModel: fleetapi.ChatModel{ID: k.ID, Label: k.Label}}
				for _, e := range k.Efforts {
					if slices.Contains(efforts, e) {
						x.Efforts = append(x.Efforts, e)
					}
				}
				out.Models = append(out.Models, x)
			}
		}
		if len(out.Models) == 0 {
			return nil
		}
		return &out
	}
}

// newSet is a pool whose people may switch, once the models are known.
func newSet(t *testing.T) (*rig, map[string]*poolHost, *[]string) {
	r, hs, order := newPool(t)
	r.MaySet = mayAll([]string{"big", "small", "plain"}, []string{"low", "high"})
	r.conf.Groups = map[string]custom.Group{"dev": {Allow: []allow.Rule{{API: allow.AgentsChat, Models: []string{"*"}}}}}
	return r, hs, order
}

func (r *rig) learn(id string) {
	r.t.Helper()
	c, _ := r.Get(id)
	for end := time.Now().Add(10 * time.Second); len(r.Known(c)) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatal("no models")
		}
	}
}

func (r *rig) set(id, model, effort string) error {
	c, _ := r.Get(id)
	return r.Switch(id, fleetapi.ChatSet{Model: model, Effort: effort}, r.MaySet(c, r.Known(c)))
}

func (r *rig) runs(id, model, effort string) {
	r.t.Helper()
	s, ok := r.Settings(id)
	if got := s.Model; !ok || got == nil || got.ID != model || s.Effort != effort {
		r.t.Errorf("it runs with %+v %q, want %s %q", got, s.Effort, model, effort)
	}
}

func TestAChoiceGoesWithTheChat(t *testing.T) {
	t.Parallel()
	r, hs, order := newSet(t)
	id := r.open("ada", "one")
	r.step(1)
	r.learn(id)
	r.runs(id, "big", "") // the account's own
	changed := r.Changed()
	if err := r.set(id, "claude-small-1", "low"); err != nil { // while a turn runs: from the next on
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Error("nobody is told of the change")
	}
	if got := hs["a1"].answer(t, r, id, "first"); got.Model != "" || got.Effort != "" {
		t.Errorf("the turn that ran had %q %q", got.Model, got.Effort)
	}
	r.step(1)
	*order = []string{"a2"}
	r.held["a1"] = true
	r.send(id, "two")
	r.step(1)
	if got := hs["a2"].answer(t, r, id, "second"); got.Model != "small" || got.Effort != "low" || got.Prev == "" {
		t.Errorf("on another agent %+v", got)
	}
	r.step(1)

	// Asleep, and fleetd new, with no models known: it holds.
	r.now = r.now.Add(custom.DefaultIdle)
	r.step(2)
	before := r.Manager
	r.boot(r.DB, r.Dir)
	r.Host, r.Pool, r.Sessions, r.MaySet = before.Host, before.Pool, before.Sessions, before.MaySet
	r.runs(id, "small", "low")
	r.send(id, "three")
	r.step(1)
	if got := hs["a2"].answer(t, r, id, "third"); got.Model != "small" || got.Effort != "low" {
		t.Errorf("after a sleep %q %q", got.Model, got.Effort)
	}
	r.step(1)

	// Half of the right goes, then all of it, and it comes back.
	turn := func(say, model, effort string) {
		t.Helper()
		r.runs(id, cmp.Or(model, "big"), effort)
		r.send(id, say)
		r.step(1)
		if got := hs["a2"].answer(t, r, id, say+"!"); got.Model != model || got.Effort != effort {
			t.Errorf("%s: %q %q", say, got.Model, got.Effort)
		}
		r.step(1)
	}
	r.learn(id)
	r.MaySet = mayAll([]string{"small"}, nil)
	turn("four", "small", "")
	r.MaySet = mayAll([]string{"plain"}, []string{"low"})
	turn("five", "", "")
	r.MaySet = nil
	turn("six", "", "")
	r.MaySet = before.MaySet
	turn("seven", "small", "low")
}

func TestWhatASwitchRefuses(t *testing.T) {
	t.Parallel()
	r, _, _ := newSet(t)
	id := r.open("ada", "")
	if err := r.set(id, "big", ""); err == nil || !strings.Contains(err.Error(), "not known now") {
		t.Errorf("before the models are known: %v", err)
	}
	r.learn(id)
	r.MaySet = mayAll([]string{"big", "plain"}, []string{"low", "high"})
	for _, x := range [][3]string{
		{"", "", "name a model"},
		{"huge", "", `no model "huge" here: choose Big, Plain`},
		{"default", "", "no model"},
		{"small", "", "Small is not among the models for you"},
		{"big", "xhigh", `Big does not know the effort "xhigh": it has low, high, max`},
		{"big", "max", "not among those for you"},
		{"plain", "low", "Plain has no efforts"},
	} {
		err := r.set(id, x[0], x[1])
		if !errors.As(err, new(ErrSwitch)) || !strings.Contains(err.Error(), x[2]) {
			t.Errorf("%q %q: %v", x[0], x[1], err)
		}
	}
	r.runs(id, "big", "")
	for _, x := range [][4]string{{"", "high", "big", "high"}, {"", "low", "big", "low"}, {"plain", "", "plain", ""}, {"big", "high", "big", "high"}, {"big", "", "big", "high"}} {
		if err := r.set(id, x[0], x[1]); err != nil {
			t.Errorf("%q: %v", x, err)
		}
		r.runs(id, x[2], x[3])
	}
	r.End(id, r.now)
	if err := r.set(id, "big", ""); !errors.Is(err, ErrEnded) {
		t.Errorf("ended: %v", err)
	}
}

func TestAnAgentThatMayNotRunTheModelIsPassedOver(t *testing.T) {
	t.Parallel()
	for _, pooled := range []bool{true, false} {
		r, hs, _ := newSet(t)
		if !pooled {
			p := r.conf.Profiles["help"]
			p.Agents = []string{"a1", "a2"}
			r.conf.Profiles["help"] = p
		}
		only := "a2"
		r.Allows = func(agent, model string) bool { return model != "small" || agent == only }
		id := r.open("ada", "one")
		r.step(1)
		r.on(id, "a1")
		hs["a1"].answer(t, r, id, "first")
		r.step(1)
		r.learn(id)
		if err := r.set(id, "small", ""); err != nil {
			t.Fatal(err)
		}
		r.send(id, "two")
		r.step(1)
		r.on(id, "a2")
		hs["a2"].answer(t, r, id, "second")
		r.step(1)
		only = "" // fleet.yaml changed: nobody may run it now
		r.send(id, "three")
		r.step(1)
		if s, _, why := r.Status(id); s != fleetapi.ChatPaused || !strings.Contains(why, "may run Small: choose another model") {
			t.Errorf("%s %q", s, why)
		}
		if err := r.set(id, "small", "low"); !errors.As(err, new(ErrNoAgentFor)) {
			t.Errorf("switched to what nobody may run: %v", err)
		}
		if err := r.set(id, "big", ""); err != nil {
			t.Error(err)
		}
		r.step(1)
		if c, _ := r.Get(id); c.Turn == nil {
			t.Error("with another model it does not go on")
		}
	}
}

func TestAContainerSaysItsModelsAndTakesTheChoice(t *testing.T) {
	t.Parallel()
	h, _ := newBox(t, `
case " $* " in *" --input-format stream-json "*)
  grep -q initialize || exit 1
  [ -z "${CLAUDE_CODE_OAUTH_TOKEN:-}" ] || exit 1
  echo '{"type":"control_response","response":{"response":{"models":[{"value":"big","displayName":"Big","supportedEffortLevels":["low"]}]}}}'
  exit ;;
esac
cat <&3 > /dev/null; cat > /dev/null
printf '%s ' "$@" > "$HOME/args"
echo '{"is_error":false,"result":"ok"}'
`, "CLAUDE_CODE_OAUTH_TOKEN=LOGIN-made-up")
	for range 2 { // before any chat, and with root's copy
		if ms, err := h.Models(t.Context()); err != nil || len(ms) != 1 || ms[0].Label != "Big" {
			t.Fatalf("%+v %v", ms, err)
		}
		if err := h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")); err != nil {
			t.Fatal(err)
		}
	}
	for _, x := range []Turn{{ID: "1-1", Model: "big", Effort: "low"}, {ID: "2-1"}} {
		x.Chat, x.UID, x.Session, x.Prompt, x.Files = "agent-1", 200001, "s"+x.ID, "hi", "sum"
		if err := h.Start(t.Context(), x); err != nil {
			t.Fatal(err)
		}
		var s Seen
		for end := time.Now().Add(20 * time.Second); s.State != "done" && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			s, _ = h.Look(t.Context(), x.Chat, x.ID)
		}
		got := strings.Join(inFiles(t, h.Base+"/agent-1/home", "--model big --effort low"), "")
		if (got != "") != (x.Effort != "") {
			t.Errorf("%+v: claude's arguments are in %q, %+v", x, got, s)
		}
	}
}
