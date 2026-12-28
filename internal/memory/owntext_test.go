package memory

import "testing"

func TestOwnTextLeavesOutTheRelatedNotes(t *testing.T) {
	for in, want := range map[string]string{
		"Priya plans the offsite.":                                     "Priya plans the offsite.",
		"Priya plans the offsite." + relationMark + "about: Paid 90k.": "Priya plans the offsite.",
	} {
		r := SearchResult{Entry: MemoryEntry{Content: in}, Excerpt: in, related: []string{"x"}}
		if r.ownOnly(); r.Entry.Content != want || r.Excerpt != want {
			t.Errorf("%q: %+v", in, r)
		}
	}
	group := aGroup()
	group.Group, group.Chat = true, "C1" // told by the event alone, as Slack's are
	alone := directChat()
	alone.Direct = true
	if !group.Asker().at.several() || alone.Asker().at.several() {
		t.Error("an asker does not know its group")
	}
}
