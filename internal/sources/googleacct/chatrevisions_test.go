package googleacct

import (
	"context"
	"testing"
	"time"
)

const revisedMsgs = `{"messages":[
 {"name":"spaces/S1/messages/m1","text":"meet at 5","createTime":"2026-11-01T10:00:00Z","lastUpdateTime":"2026-11-01T10:05:00Z","sender":{"name":"users/300","type":"HUMAN"}},
 {"name":"spaces/S1/messages/m2","createTime":"2026-11-01T10:01:00Z","deleteTime":"2026-11-01T10:06:00Z","sender":{"name":"users/300","type":"HUMAN"},"deletionMetadata":{"deletionType":"SPACE_OWNER"}}
]}`

// Through the API, a space's recent messages come with their edit time, and
// deleted ones with who deleted them; through gog nothing is known.
func TestChatRevisionsComeFromTheAPI(t *testing.T) {
	f, c := gwsOnly()
	f.on("gws", "", "chat spaces messages list", reply{out: revisedMsgs})
	revs, known, err := c.ChatRevisions(context.Background(), acctAddr, "spaces/S1", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), 50)
	if err != nil || !known || len(revs) != 2 {
		t.Fatalf("revs %+v known %v err %v", revs, known, err)
	}
	if r := revs[0]; r.Text != "meet at 5" || !r.Updated.After(r.Created) || r.Deleted {
		t.Errorf("edit %+v", r)
	}
	if r := revs[1]; !r.Deleted || r.DeletedBy != "SPACE_OWNER" || r.Updated.Minute() != 6 {
		t.Errorf("deletion %+v", r)
	}
	if p := params(t, f.find(t, "gws", "chat", "messages", "list")); p["showDeleted"] != true || p["orderBy"] != "createTime desc" {
		t.Errorf("params %v: deleted messages or the newest first not asked for", p)
	}

	_, g := gogOnly()
	if _, known, err := g.ChatRevisions(context.Background(), acctAddr, "spaces/S1", time.Now(), 50); known || err != nil {
		t.Fatalf("gog: known %v err %v, want unknown", known, err)
	}
}

// A space's members and managers; only joined members count, and
// apps are told apart.
func TestChatRosterFromTheAPI(t *testing.T) {
	f, c := gwsOnly()
	f.on("gws", "", "chat spaces members list", reply{out: `{"memberships":[
 {"role":"ROLE_MEMBER","state":"JOINED","member":{"name":"users/300"}},
 {"role":"ROLE_MANAGER","state":"JOINED","member":{"name":"users/400"}},
 {"role":"ROLE_MEMBER","state":"JOINED","member":{"name":"users/600","type":"BOT"}},
 {"role":"ROLE_MEMBER","state":"INVITED","member":{"name":"users/500"}}]}`})
	m, known, err := c.ChatRoster(acctAddr).Members(context.Background(), "spaces/S1")
	if err != nil || !known || len(m.People) != 3 || len(m.Apps) != 1 || m.Apps[0] != "users/600" || len(m.Admins) != 1 || m.Admins[0] != "users/400" {
		t.Fatalf("members %+v known %v err %v", m, known, err)
	}
}
