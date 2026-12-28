package toolscope

import (
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
	"testing"
	"time"
)

func TestAnotherCircleIsOfferedOnlyWhatItCouldBeAllowed(t *testing.T) {
	Set(Rules{People: true, Config: Config{SharedAccounts: []string{"company"}}})
	t.Cleanup(func() { Set(Rules{}) })
	for name, want := range map[string]bool{
		"memory.retrieve":       true,
		"comms.send":            true,
		"whatsapp.read":         true,
		"google.mail.read":      true,
		"shell.exec":            false,
		"file.read":             false,
		"http.request":          false,
		"browser":               false,
		"gmail.read":            false,
		"github.read@company":   true,
		"github.read@personal":  false,
		"whatsapp_list_chats":   false,
		"profile_read":          false,
		"a.tool.nobody.classed": false,
	} {
		if got := Offered(name); got != want {
			t.Errorf("%s offered: %v, want %v", name, got, want)
		}
	}
}

// Whether a tool may be used for somebody else is said by the tool, not by its
// name: one that does not say it starts nothing is neither shown nor run.
func TestAToolThatDoesNotSayItStartsNothingIsTheOperators(t *testing.T) {
	Set(Rules{People: true})
	t.Cleanup(func() { Set(Rules{}) })
	chat := memory.ChatSource("whatsapp", "main", "dana@example", "dana", "m1", time.Now())
	theirs, own := memory.WithSource(t.Context(), chat), memory.WithSource(t.Context(), memory.Internal("app"))
	says, silent := tools.ToolManifest{Name: "tools.search", StartsNothing: true}, tools.ToolManifest{Name: "tools.search"}
	if !OfferedTool(says) || RefuseTool(theirs, says, nil) != "" {
		t.Error("a tool that starts nothing is kept from a colleague")
	}
	if OfferedTool(silent) || RefuseTool(theirs, silent, nil) == "" {
		t.Error("a tool that says nothing is a colleague's")
	}
	if why := RefuseTool(own, silent, nil); why != "" {
		t.Errorf("the operator is refused: %s", why)
	}
	Set(Rules{})
	if why := RefuseTool(theirs, silent, nil); why != "" {
		t.Errorf("with people off: %s", why)
	}
}

func TestOnlyTheOperatorNotifiesPeopleOfTheFleet(t *testing.T) {
	if ClassOf("app.notify") != OperatorData || OfferedTool(tools.ToolManifest{Name: "app.notify"}) {
		t.Error("app.notify sends with the fleet's full token, and somebody else is offered it")
	}
}
