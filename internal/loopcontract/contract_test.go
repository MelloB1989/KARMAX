// Package loopcontract keeps the schemas karmax-loops checks its tool calls against equal to the real manifests.
package loopcontract

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/MelloB1989/karmax/internal/connectors/linkedin"
	"github.com/MelloB1989/karmax/internal/connectors/x"
	"github.com/MelloB1989/karmax/internal/sessionconsult"
	"github.com/MelloB1989/karmax/internal/sources/googleacct"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	wacli "github.com/MelloB1989/wacli/tools"
)

var update = flag.Bool("update", false, "rewrite testdata/tools.json from the real manifests")

// loopTools are the tools karmax-loops calls through the tool host function.
var loopTools = []string{
	"whatsapp_send_message", "whatsapp_search_messages", "whatsapp_list_chats", "whatsapp.monitored",
	"google", "activity.recent", "x.post", "linkedin.post",
	"gchat.send", "gchat.messages", "sessions.consult",
}

const contractFile = "testdata/tools.json"

// realSchemas is each loop tool's parameters as the daemon registers it, descriptions aside.
func realSchemas(t *testing.T) map[string]any {
	t.Helper()
	params := map[string]json.RawMessage{}
	wa := builtin.RouteWhatsAppSend(builtin.AttributeSpeakers(builtin.GuardUntrusted(
		builtin.FromGoFunctionTools(wacli.All(wacli.New(""))), "WhatsApp"), nil), nil)
	all := append(wa, &builtin.WhatsAppMonitoredTool{}, &builtin.GogTool{}, &builtin.ActivityTool{}, &sessionconsult.Tool{})
	for _, tl := range append(all, googleacct.Tools(nil, nil, "", nil)...) {
		m := tl.Manifest()
		params[tools.CanonicalName(m.Name)] = m.Parameters
	}
	for _, ct := range append(x.New(nil, nil).Tools(), linkedin.New(nil, nil).Tools()...) {
		params[tools.CanonicalName(ct.Name)] = ct.Parameters
	}
	out := map[string]any{}
	for _, name := range loopTools {
		raw, ok := params[tools.CanonicalName(name)]
		if !ok {
			t.Fatalf("no tool named %s is registered any more; a loop calls it", name)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("%s: parameters are not JSON: %v", name, err)
		}
		out[name] = stripDescriptions(schema)
	}
	return out
}

// stripDescriptions keeps a schema's shape: prose changes are not contract changes.
func stripDescriptions(schema map[string]any) map[string]any {
	delete(schema, "description")
	if props, ok := schema["properties"].(map[string]any); ok {
		for _, p := range props {
			if m, ok := p.(map[string]any); ok {
				stripDescriptions(m)
			}
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		stripDescriptions(items)
	}
	return schema
}

// The schemas loops test their calls against are the ones the daemon serves.
func TestTheLoopContractIsTheRealManifests(t *testing.T) {
	got := realSchemas(t)
	if *update {
		raw, _ := json.MarshalIndent(got, "", "  ")
		if err := os.WriteFile(filepath.FromSlash(contractFile), append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(filepath.FromSlash(contractFile))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for _, name := range loopTools {
		if !reflect.DeepEqual(got[name], want[name]) {
			g, _ := json.Marshal(got[name])
			w, _ := json.Marshal(want[name])
			t.Errorf("%s drifted from the loop contract:\n contract %s\n real     %s\n"+
				"run go test ./internal/loopcontract -update, and copy %s to karmax-loops workflows/internal/contract/tools.json",
				name, w, g, contractFile)
		}
	}
	if len(want) != len(loopTools) {
		t.Errorf("the contract names %d tools, loops call %d", len(want), len(loopTools))
	}
}
