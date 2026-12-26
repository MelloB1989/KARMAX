// Package switches reads every KARMAX switch of the second round one way.
//
// A switch's value has its spaces cut and any case. Unset or empty is its
// default (off, unless the switch says otherwise). 0, false, off and no are
// off; 1, true, on and yes are on. A switch with levels (shadow, mark, ...)
// takes their names too, and on means the level named in its spec. A switch
// that holds a time or a number takes one. Anything else is the default, and
// Check names the switch once at start, with the values it knows but never
// the value it was given, which may be a secret pasted in the wrong place.
package switches

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Env is where switches are read: os.Getenv, or a test's map.
type Env func(string) string

// kind is how a switch's value is read.
type kind int

const (
	flag     kind = iota // on or off
	level                // off, on, or one of its levels
	duration             // a time such as 30s
	number               // a whole number
	limit                // calls a day, and tokens: "5000", "5000,20000000" or ",20000000"
)

// spec is one switch.
type spec struct {
	kind kind
	// unset is the value of an unset switch, as it would be written ("" is
	// off). on is what on, 1, true and yes mean; for a level, a level's name.
	unset, on string
	// levels are a level switch's names besides on and off.
	levels []string
	// offIs is what off means for a duration or a number: "" when it cannot
	// be off, and off is then not a value it knows.
	offIs string
	// least is a number's least value.
	least int
}

// Specs are every switch this package reads, by name.
var specs = map[string]spec{
	"KARMAX_COALESCE":        {kind: duration, on: "2s", offIs: "0s"},
	"KARMAX_COALESCE_SHADOW": {kind: duration, on: "2s", offIs: "0s"},
	"KARMAX_COALESCE_LOOPS":  {kind: duration, on: "30s", offIs: "0s"},
	// What news may wait in lanes, and how long the screener may be silent.
	"KARMAX_COALESCE_MAX":         {kind: number, unset: "2000", least: 2},
	"KARMAX_COALESCE_MAX_LANE":    {kind: number, unset: "500", least: 2},
	"KARMAX_COALESCE_SCREEN_DOWN": {kind: duration, unset: "10m", on: "10m"},

	"KARMAX_COMMS_DURABLE_ACK":   {kind: flag},
	"KARMAX_COMMS_REQUIRE_TOKEN": {kind: flag},
	"KARMAX_COMMS_REVISIONS":     {kind: flag},
	"KARMAX_COMMS_SEND_ONCE":     {kind: flag},

	"KARMAX_MEMORY_AUTOFILES":     {kind: flag},
	"KARMAX_MEMORY_AUTOFILES_MAX": {kind: number, unset: "50", least: 1},
	"KARMAX_MEMORY_CAPTURE":       {kind: flag},
	"KARMAX_MEMORY_FACTS":         {kind: level, on: "on", levels: []string{"told", "mark"}},
	"KARMAX_MEMORY_FACTCHECK":     {kind: level, on: "on", levels: []string{"shadow", "fields"}},
	"KARMAX_MEMORY_FIND":          {kind: flag},
	"KARMAX_MEMORY_LIVE":          {kind: flag},
	"KARMAX_MEMORY_MERGE_CALLS":   {kind: number, unset: "3", least: 1},
	"KARMAX_MEMORY_MERGE_SWEEP":   {kind: level, on: "on", levels: []string{"shadow"}},
	"KARMAX_MEMORY_NEWEST_PART":   {kind: level, on: "on", levels: []string{"shadow"}},
	"KARMAX_MEMORY_OUTBOX":        {kind: flag},
	"KARMAX_MEMORY_OUTBOX_PACE":   {kind: duration, unset: "60s", on: "60s", offIs: "0s"},
	"KARMAX_MEMORY_PACK":          {kind: flag},
	"KARMAX_MEMORY_RECONCILE":     {kind: level, on: "on", levels: []string{"merge"}},
	"KARMAX_MEMORY_SCOPES":        {kind: level, on: "on", levels: []string{"shadow"}},
	"KARMAX_MEMORY_PEOPLE_DIRS":   {kind: level, on: "on", levels: []string{"shadow"}},
	"KARMAX_MEMORY_SEARCH_WIDE":   {kind: flag},
	"KARMAX_MEMORY_SKILLS":        {kind: flag},

	"KARMAX_WORK":               {kind: level, on: "on", levels: []string{"shadow"}},
	"KARMAX_WORK_CLAIMS":        {kind: flag},
	"KARMAX_WORK_CONTEXT":       {kind: flag},
	"KARMAX_WORK_CHAT_TEXT":     {kind: flag},
	"KARMAX_WORK_QUOTE_FACT":    {kind: flag},
	"KARMAX_WORK_NO_ASK_SYSTEM": {kind: flag, unset: "on"},
	"KARMAX_WORK_UNSURE":        {kind: flag},
	"KARMAX_WORK_OLD":           {kind: flag},
	"KARMAX_WORK_STICKY":        {kind: duration, on: "30m", offIs: "0s"},
	"KARMAX_WORK_CANDIDATES":    {kind: number, unset: "12", least: 1},
	"KARMAX_WORK_SESSIONS":      {kind: number, unset: "4", least: 0},
	"KARMAX_WORK_TAKE_UP":       {kind: duration, unset: "30m", on: "30m"},
	"KARMAX_WORK_ANSWER_WAIT":   {kind: duration, unset: "2m", on: "2m"},
	"KARMAX_WORK_URGENT_WAIT":   {kind: duration, unset: "2m", on: "2m"},
	"KARMAX_WORK_BEGIN_WAIT":    {kind: duration, unset: "1m", on: "1m", offIs: "off"},

	"KARMAX_PEOPLE":    {kind: level, on: "on", levels: []string{"shadow"}},
	"KARMAX_SELFCHECK": {kind: flag},
	"KARMAX_SELFSHIP":  {kind: flag},
	"KARMAX_JEV_DAILY": {kind: limit},
}

// Names are every switch this package reads.
func Names() []string {
	out := make([]string, 0, len(specs))
	for n := range specs {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func isOn(v string) bool  { return v == "1" || v == "true" || v == "on" || v == "yes" }
func isOff(v string) bool { return v == "0" || v == "false" || v == "off" || v == "no" }

// limitForm is a limit: calls, or calls and tokens, digits with "_" between.
var limitForm = regexp.MustCompile(`^([0-9][0-9_]*)?(,[0-9][0-9_]*)?$`)

// read is a switch's value as its spec reads it, written as a value would
// be ("" is off), and whether the value given was one it knows.
func (e Env) read(name string) (string, bool) {
	s, ok := specs[name]
	if !ok {
		panic("switches: " + name + " is not a switch this package knows")
	}
	v := strings.ToLower(strings.TrimSpace(e(name)))
	if v == "" {
		return s.unset, true
	}
	switch s.kind {
	case flag:
		if isOn(v) {
			return "on", true
		}
		if isOff(v) {
			return "", true
		}
	case level:
		if isOn(v) {
			return s.on, true
		}
		if isOff(v) {
			return "", true
		}
		if slices.Contains(s.levels, v) {
			return v, true
		}
	case duration:
		if isOn(v) {
			return s.on, true
		}
		if isOff(v) && s.offIs != "" {
			return s.offIs, true
		}
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return v, true
		}
		if d, err := time.ParseDuration(v); err == nil && d == 0 && s.offIs != "" {
			return s.offIs, true
		}
	case number:
		if n, err := strconv.Atoi(v); err == nil && n >= s.least {
			return v, true
		}
	case limit:
		if isOff(v) && v != "0" {
			return "", true
		}
		if v != "," && limitForm.MatchString(v) {
			return v, true
		}
	}
	return s.unset, false
}

// On reports an on-or-off switch on.
func (e Env) On(name string) bool { v, _ := e.read(name); return v == "on" }

// Level is a level switch's level: "" for off, "on", or one of its levels.
func (e Env) Level(name string) string { v, _ := e.read(name); return v }

// Duration is a time switch's time; 0 is off, and below 0 is "off" for a
// wait that can be off.
func (e Env) Duration(name string) time.Duration {
	v, _ := e.read(name)
	if v == "off" {
		return -1
	}
	d, _ := time.ParseDuration(v)
	return d
}

// Number is a number switch's number.
func (e Env) Number(name string) int { v, _ := e.read(name); n, _ := strconv.Atoi(v); return n }

// Limit is a limit switch's calls and tokens a day, each -1 when it sets
// none; both -1 is no limit.
func (e Env) Limit(name string) (calls, tokens int64) {
	v, _ := e.read(name)
	calls, tokens = -1, -1
	c, t, _ := strings.Cut(v, ",")
	if c != "" {
		calls, _ = strconv.ParseInt(strings.ReplaceAll(c, "_", ""), 10, 64)
	}
	if t != "" {
		tokens, _ = strconv.ParseInt(strings.ReplaceAll(t, "_", ""), 10, 64)
	}
	return calls, tokens
}

// Known reports a switch unset, or set to a value it knows.
func (e Env) Known(name string) bool { _, ok := e.read(name); return ok }

// Warning is why a switch is not as it was set, "" when it is: it names the
// switch and the values it knows, never the value it was given.
func (e Env) Warning(name string) string {
	if e.Known(name) {
		return ""
	}
	return fmt.Sprintf("%s is set to a value it does not know, so it is %s. It knows: %s", name, fallback(specs[name]), knows(specs[name]))
}

// Check is one warning for each switch set to a value it does not know.
func (e Env) Check() []string {
	var out []string
	for _, n := range Names() {
		if w := e.Warning(n); w != "" {
			out = append(out, w)
		}
	}
	return out
}

// fallback is what a switch is when its value is not known.
func fallback(s spec) string {
	switch {
	case s.kind == limit:
		return "no limit"
	case s.unset == "":
		return "off"
	case s.kind == flag:
		return "on, as when unset"
	}
	return s.unset + ", as when unset"
}

// knows are the values a switch takes, for a warning.
func knows(s spec) string {
	switch s.kind {
	case flag:
		return "1, true, on, yes; 0, false, off, no; unset"
	case level:
		return fmt.Sprintf("%s; 1, true, on, yes (%s); 0, false, off, no; unset", strings.Join(s.levels, ", "), s.on)
	case duration:
		w := fmt.Sprintf("a time such as 30s or 5m; 1, true, on, yes (%s)", s.on)
		if s.offIs != "" {
			w += "; 0, false, off, no"
		}
		return w + "; unset"
	case number:
		return fmt.Sprintf("a whole number from %d; unset (%s)", s.least, s.unset)
	}
	return "calls a day (5000), calls and tokens (5000,20000000), tokens only (,20000000); 0 for none; off, false, no or unset for no limit"
}

// osEnv is the daemon's own environment.
var osEnv = Env(os.Getenv)

// On, Level, Duration, Number, Limit and Check read the daemon's environment.
func On(name string) bool                     { return osEnv.On(name) }
func Level(name string) string                { return osEnv.Level(name) }
func Duration(name string) time.Duration      { return osEnv.Duration(name) }
func Number(name string) int                  { return osEnv.Number(name) }
func Limit(name string) (calls, tokens int64) { return osEnv.Limit(name) }
func Check() []string                         { return osEnv.Check() }
func Warning(name string) string              { return osEnv.Warning(name) }
