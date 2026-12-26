package memory

import (
	"context"
	"strings"
	"testing"
)

func TestDbgSlugPaths(t *testing.T) {
	for _, c := range []struct{ name, a, b string }{
		{"devanagari", "2026-11-05 — आशा", "2026-11-05 — बो"},
		{"telugu", "2026-11-05 — అమ్మ", "2026-11-05 — నాన్న"},
		{"equal", "Desk", "Desk"},
		{"emoji", "🎉", "🚀"},
	} {
		for _, outbox := range []bool{true, false} {
			r := newOutRig(t)
			if !outbox {
				r.restart(false)
			}
			doc := "Lead.\n\n## " + c.a + "\n\nAsha is in Pune.\n\n## " + c.b + "\n\nBo is in Goa."
			r.st.files[oldPath] = doc
			h := oldPath + "#" + serverSlug(c.a)
			ok, err := r.m.ForgetFact(context.Background(), h)
			if outbox {
				r.settle()
			}
			got := r.st.doc(oldPath)
			e, _ := r.m.load(context.Background(), oldPath)
			view := ""
			if e != nil {
				view = e.Content
			}
			t.Logf("%s outbox=%v %q: %v %v | store asha=%v bo=%v | view asha=%v bo=%v", c.name, outbox, h, ok, err,
				strings.Contains(got, "Asha"), strings.Contains(got, "Goa"), strings.Contains(view, "Asha"), strings.Contains(view, "Goa"))
		}
	}
}
