package desk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/claudemodels"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

var theModels = []claudemodels.Model{
	{ID: "default", Resolved: "claude-opus-5-6", Label: "Default (recommended)", Efforts: claudemodels.Efforts},
	{ID: "opus", Resolved: "claude-opus-5-6", Label: "Opus 5.6", Efforts: claudemodels.Efforts},
	{ID: "fable", Resolved: "claude-fable-5-2", Label: "Fable", Efforts: claudemodels.Efforts},
	{ID: "sonnet", Resolved: "claude-sonnet-5-6", Label: "Sonnet 5.6", Efforts: claudemodels.Efforts},
	{ID: "haiku", Resolved: "claude-haiku-5-5", Label: "Haiku", Efforts: claudemodels.Efforts},
}

// The keys for the dialog as Claude Code 2.1.356 draws it: never Enter or a digit there, for they save a default.
func TestMenuKeys(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("testdata", "models", name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		return fromMenu(string(b))
	}
	picker, confirm := read("picker"), read("confirm")
	if picker == "" || confirm == "" {
		t.Fatal("the recorded dialogs are not seen")
	}
	for _, k := range []struct{ model, effort, key string }{
		{"sonnet", "", "s"}, {"haiku", "", "Down"}, {"opus", "", "Up"}, {"fable", "max", "Up"},
		{"sonnet", "medium", "s"}, {"sonnet", "max", "Right"}, {"sonnet", "low", "Left"}, {"", "low", "Left"}, {"", "medium", "s"},
	} {
		d := menu{effort: k.effort}
		if m, ok := claudemodels.Find(theModels, k.model); ok {
			d.model = &m
		}
		if got, err := d.next(picker); err != nil || got.key != k.key {
			t.Errorf("%s %s: %q %v, want %q", k.model, k.effort, got.key, err, k.key)
		}
	}
	d := menu{}
	if k, err := d.next(confirm); err == nil {
		t.Errorf("a question nobody led to is answered with %q", k.key)
	}
	d.sent = true
	if k, err := d.next(confirm); err != nil || k.key != "Enter" {
		t.Errorf("the question: %q %v", k.key, err)
	}
	if k, err := (&menu{}).next(strings.Replace(picker, "s to use this session only · ", "", 1)); !errors.Is(err, ErrNotTaking) {
		t.Errorf("a dialog without the choice: %q %v", k.key, err)
	}
	other := theModels[1]
	other.ID, other.Label = "other", "Other 1"
	if _, err := (&menu{model: &other}).next(picker); !errors.Is(err, ErrNotTaking) {
		t.Errorf("a model it does not offer: %v", err)
	}
	if fromMenu(rule+"\n  Ask · Colour\n\n  ↑/↓ to navigate · esc to cancel") != "" {
		t.Error("a question passes for the dialog")
	}
}

func TestRanWith(t *testing.T) {
	t.Parallel()
	answer := func(model, effort string) string {
		return `{"type":"assistant","timestamp":"2026-01-02T03:04:05Z","effort":"` + effort + `","message":{"model":"` + model + `","content":[]}}` + "\n"
	}
	said := func(s string) string {
		return `{"type":"user","message":{"content":"<local-command-stdout>` + s + `</local-command-stdout>"}}` + "\n"
	}
	for name, k := range map[string]struct{ text, model, effort string }{
		"none":             {"", "", ""},
		"an answer":        {answer("claude-opus-5-6", "medium"), "claude-opus-5-6", "medium"},
		"a switch":         {answer("claude-opus-5-6", "medium") + said("Set model to `Sonnet 5.6` for this session only with `max` effort"), "Sonnet 5.6", "max"},
		"to the default":   {said("Set model to `Opus 5.6 (default)` for this session only"), "Opus 5.6", ""},
		"a saved one":      {said("Set model to `Haiku 5.5` and saved as your default for new sessions"), "Haiku 5.5", ""},
		"an effort":        {answer("m", "low") + said("Set effort level to xhigh (this session only): Deeper"), "m", "xhigh"},
		"an error's":       {answer("m", "low") + answer("<synthetic>", ""), "m", "low"},
		"a person's words": {`{"type":"user","message":{"content":"Set model to Sonnet"}}` + "\n", "", ""},
		"a subagent's":     {strings.Replace(answer("m", "low"), `{"type"`, `{"isSidechain":true,"type"`, 1), "", ""},
	} {
		if model, effort, _ := ranWith([]byte(k.text)); model != k.model || effort != k.effort {
			t.Errorf("%s: %q %q", name, model, effort)
		}
	}
	for name, want := range map[string]string{"claude-sonnet-5-6": "sonnet", "Opus 5.6 (default)": "opus", "Haiku 5.5": "haiku", "Fable 5.2": "fable", "Gone 1": ""} {
		if m, _ := modelNamed(claudemodels.Named(theModels), name); m.ID != want {
			t.Errorf("%s is %q", name, m.ID)
		}
	}
}

// menuDesk has a session whose claude shows the /model dialog, saves on Enter and digits, and logs its keys.
func menuDesk(t *testing.T, status, box string) (d *testDesk, name, keys, saved string) {
	t.Helper()
	d = newTestDesk(t)
	keys, saved = filepath.Join(t.TempDir(), "keys"), filepath.Join(d.home, "saved")
	cdir := filepath.Join(d.home, ".claude")
	testexec.WriteScript(t, d.Claude, `#!/usr/bin/env python3
import os,sys,tty,json,re
R="─"*60; models=["Default (recommended)","Opus","Fable","Sonnet","Haiku"]; full=["Opus 5.6","Opus 5.6","Fable 5.2","Sonnet 5.6","Haiku 5.5"]
E=["Low","Medium","High","xHigh","Max"]
tty.setraw(0); os.makedirs("`+cdir+`/sessions",exist_ok=True)
said=[];box="";hint="`+box+`";mode="";cur=0;now=0;eff=1
def put(L): os.write(1,("\x1b[?2004h\x1b[H\x1b[2J"+"\r\n".join(L)).encode())
def draw():
    if mode=="pick":
        L=["▔"*60,"  Select model","  Your pick is the default for new sessions.",""]+["  %s %d. %-24s%s  %s · words · $1"%("❯" if i==cur else " ",i+1,m," ✔" if i==now else "",full[i]) for i,m in enumerate(models)]
        put(said+L+["","  ◐ %s effort ←/→ to adjust"%E[eff],"","  ↑/↓ to navigate · s to use this session only · enter to save · esc to cancel"])
    elif mode=="ask":
        put(said+["▔"*60,"  Switch model?","","  ❯ 1. Yes, switch to "+full[cur],"    2. No, go back","","  enter to confirm · esc to cancel"])
    else:
        put(said+[R,"❯ "+(box or hint),R]+(["  /model    Switch model"] if box.startswith("/") else []))
def done():
    global now,mode
    now=cur; mode=""; said.append("❯ /model"); said.append("  ⎿  Set model to "+full[cur]+" for this session only with "+E[eff].lower()+" effort")
draw()
json.dump({"pid":os.getpid(),"sessionId":sys.argv[2],"status":"`+status+`","name":"x"},open("`+cdir+`/sessions/%d.json"%os.getpid(),"w"))
while True:
    k=os.read(0,64).decode()
    open("`+keys+`","a").write(repr(k)+"\n")
    if mode=="pick":
        if k=="\x1b[A": cur=max(cur-1,0)
        elif k=="\x1b[B": cur=min(cur+1,4)
        elif k=="\x1b[C": eff=min(eff+1,4)
        elif k=="\x1b[D": eff=max(eff-1,0)
        elif k=="\x1b": mode=""
        elif k=="s":
            if cur==4: mode="ask"
            else: done()
        else: open("`+saved+`","w").write(k)
    elif mode=="ask":
        if k=="\r": done()
        else: mode=""
    elif k=="\r" and box=="/model": box="";mode="pick";cur=now
    elif k=="\x15": box=""
    else: box+=k
    draw()
`)
	s := d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~/code"})
	d.models.all, d.models.until = theModels, time.Now().Add(time.Hour)
	eventually(t, "its box", func() bool {
		starting, err := d.takes(context.Background(), s.Name)
		return !starting && err == nil
	})
	return d, s.Name, keys, saved
}

func TestSwitch(t *testing.T) {
	t.Parallel()
	d, s, keys, saved := menuDesk(t, "idle", `\x1b[7mr\x1b[0;2mun the tests\x1b[0m`)
	ctx, id := context.Background(), d.claudeOf("lead-shop")
	for _, k := range []struct{ model, effort, id, now string }{
		{"claude-sonnet-5-6", "low", "sonnet", "low"}, // over a suggestion
		{"", "max", "sonnet", "max"},
		{"haiku", "", "haiku", "max"}, // asked whether it is meant; the effort is as Claude Code confirms it
		{"haiku", "", "haiku", "max"}, // the same again
		{"opus", "high", "opus", "high"},
		{"haiku", "high", "haiku", "high"},
		{"", "low", "haiku", "low"}, // the model of the switch before stays
	} {
		if err := d.Switch(ctx, s, fleetapi.ChatSet{Model: k.model, Effort: k.effort}, nil); err != nil {
			screen, _ := d.screen(ctx, s)
			t.Fatalf("%s %s: %v\n%s\n%s", k.model, k.effort, err, screen, typed(keys))
		}
		got, err := d.Settings(ctx, "", id)
		if err != nil || got.Model == nil || got.Model.ID != k.id || got.Effort != k.now {
			t.Errorf("%s %s: now %+v %v", k.model, k.effort, got, err)
		}
	}
	if typed(saved) != "" {
		t.Errorf("a default was saved by %q", typed(saved))
	}
}

// Nothing is typed into a session that is at work or where somebody types, nor for one who no longer may.
func TestSwitchOnlyWhenIdle(t *testing.T) {
	t.Parallel()
	gone := errors.New("no longer")
	for name, k := range map[string]struct {
		status, box string
		may         func() error
		set         fleetapi.ChatSet
		want        error
	}{
		"at work":           {"busy", "", nil, fleetapi.ChatSet{Model: "opus"}, ErrNotTaking},
		"a draft":           {"idle", "half typed", nil, fleetapi.ChatSet{Model: "opus"}, ErrNotTaking},
		"no longer allowed": {"idle", "", func() error { return gone }, fleetapi.ChatSet{Model: "opus"}, gone},
		"no such model":     {"idle", "", nil, fleetapi.ChatSet{Model: "opus\r/exit"}, ErrInvalid},
		"no such effort":    {"idle", "", nil, fleetapi.ChatSet{Effort: "huge"}, ErrInvalid},
		"nothing":           {"idle", "", nil, fleetapi.ChatSet{}, ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, s, keys, _ := menuDesk(t, k.status, k.box)
			if err := d.Switch(context.Background(), s, k.set, k.may); !errors.Is(err, k.want) {
				t.Errorf("%v, want %v", err, k.want)
			}
			if got := typed(keys); got != "" {
				t.Errorf("keys %s", got)
			}
		})
	}
}
