package claudemodels

import (
	"slices"
	"strings"
	"testing"
)

// As Claude Code 2.1.356 says it, shortened.
const said = `{"type":"system","subtype":"init"}
no json
{"type":"control_response","response":{"subtype":"success","request_id":"models","response":{"commands":[],"models":[
{"value":"default","resolvedModel":"claude-opus-5-6","displayName":"Default (recommended)","supportsEffort":true,"supportedEffortLevels":["low","high"]},
{"value":"opus","resolvedModel":"claude-opus-5-6","displayName":"Opus","supportsEffort":true,"supportedEffortLevels":["low","high","new"]},
{"value":"small","resolvedModel":"claude-small-1"}]}}}
`

func TestParse(t *testing.T) {
	text := strings.Replace(strings.ReplaceAll(said, ",\n{", ",{"), "[\n{", "[{", 1)
	ms, err := Parse(strings.NewReader(text))
	if err != nil || len(ms) != 3 {
		t.Fatalf("%+v %v", ms, err)
	}
	if m, ok := Default(ms); !ok || m.ID != "opus" {
		t.Errorf("the default is %+v", m)
	}
	if _, ok := Default(ms[1:]); ok {
		t.Error("a default that is not said")
	}
	ms = Named(ms)
	if len(ms) != 2 {
		t.Errorf("named %+v", ms)
	}
	if m, ok := Find(ms, "claude-opus-5-6"); !ok || m.ID != "opus" || m.Label != "Opus" || !slices.Equal(m.Efforts, []string{"low", "high"}) {
		t.Errorf("%+v", m)
	}
	if m, ok := Find(ms, "small"); !ok || m.Label != "small" || len(m.Efforts) != 0 {
		t.Errorf("%+v", m)
	}
	if _, ok := Find(ms, ""); ok {
		t.Error("no name is a model")
	}
	for _, bad := range []string{"", "x\n", `{"type":"control_response","response":{"error":"no"}}`, `{"type":"control_response","response":{}}`} {
		if ms, err := Parse(strings.NewReader(bad)); err == nil {
			t.Errorf("%q: %+v", bad, ms)
		}
	}
}
