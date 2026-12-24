package sessiontoken

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

func TestATokenSaysWhoseItIs(t *testing.T) {
	if token, b := Read(ForSession("shared", "agent:a.b/c")); token != "shared" || b.Session != "agent:a.b/c" || b.Source != nil {
		t.Errorf("%q %+v", token, b)
	}
	chat := memory.ChatSource("whatsapp", "main", "dana@example", "dana", "m1", time.Now())
	if token, b := Read(ForSource("shared", chat)); token != "shared" || b.Source == nil || !reflect.DeepEqual(b.Source.Asker(), chat.Asker()) {
		t.Errorf("%q %+v", token, b)
	}
	if token, b := Read(ForSource("shared", memory.Internal("app"))); token != "shared" || !b.Source.Asker().Operator {
		t.Errorf("%q %+v", token, b)
	}
	// Nobody known, and no token at all, stay what they were.
	if ForSource("shared", memory.Source{}) != "shared" || ForSession("", "k") != "" || ForSource("", chat) != "" {
		t.Error("a name was put behind nothing")
	}
}

func TestANameCannotBeMadeUp(t *testing.T) {
	mine, theirs := ForSession("shared", "mine"), ForSession("shared", "theirs")
	a, b := strings.Split(mine, "."), strings.Split(theirs, ".")
	for _, shown := range []string{
		"shared", "shared.", "shared..", "shared." + b[1], "shared." + b[1] + ".", // no signature
		"shared." + b[1] + "." + a[2], // another name's
		"other." + a[1] + "." + a[2],  // another token's
		mine + "x", ".", "",
	} {
		if token, who := Read(shown); token != shown || who != (Bearer{}) {
			t.Errorf("%q is read as %q of %+v", shown, token, who)
		}
	}
}
