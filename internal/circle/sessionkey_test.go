package circle

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

func TestASessionsKeyCarriesTheRights(t *testing.T) {
	group := memory.ChatSource("whatsapp", "main", "1@g.us", "dana", "m", time.Now()).Asker()
	other := memory.ChatSource("whatsapp", "main", "2@g.us", "dana", "m", time.Now()).Asker()
	keys := map[string]string{}
	for name, who := range map[string]memory.Asker{"operator": memory.TheOperator, "group": group, "other": other, "nobody": {}} {
		key := SessionKeyFor("agent:a", who)
		base, others := SessionKeyOf(key)
		if base != "agent:a" || others != (name != "operator") {
			t.Errorf("%s: %q is %q, others' %v", name, key, base, others)
		}
		if was, twice := keys[key]; twice {
			t.Errorf("%s and %s share %q", name, was, key)
		}
		keys[key] = name
	}
	if keys["agent:a"] != "operator" {
		t.Error("the operator's session has another key")
	}
	// A key that already names another's session does not lead a caller there.
	if theirs := SessionKeyFor("agent:a", other); SessionKeyFor(theirs, group) == theirs || SessionKeyFor(theirs, memory.Asker{}) == theirs {
		t.Error("a group reaches another group's session by naming it")
	}
}
