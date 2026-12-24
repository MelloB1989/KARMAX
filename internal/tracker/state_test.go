package tracker

import (
	"testing"
	"time"
)

func TestATrackersOwnTimeAndState(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Unix()
	const times = `"created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T12:00:00Z","closed_at":"2026-12-01T11:00:00Z"`
	gitHub := func(event, action, times string) *normalized {
		key := map[string]string{"issues": "issue", "pull_request": "pull_request"}[event]
		return parseGitHub(event, []byte(`{"action":"`+action+`","repository":{"full_name":"acme/api"},"`+key+`":{"number":12,`+times+`}}`))
	}
	for name, c := range map[string]struct {
		n     *normalized
		at    int64
		state string
	}{
		"opened":           {gitHub("issues", "opened", times), at, ""},
		"closed":           {gitHub("pull_request", "closed", times), at + 3600, ""},
		"reopened":         {gitHub("pull_request", "reopened", times), at + 7200, ""},
		"null":             {gitHub("issues", "closed", `"closed_at":null`), 0, ""},
		"jira":             {parseJira([]byte(`{"webhookEvent":"jira:issue_updated","timestamp":1796119200123,"issue":{"key":"OPS-44","fields":{"updated":"2026-12-01T09:00:00.000+0000"}}}`)), at, ""},
		"jira's updated":   {parseJira([]byte(`{"webhookEvent":"jira:issue_updated","issue":{"key":"OPS-44","fields":{"updated":"2026-12-01T15:30:00.000+0530"}}}`)), at, ""},
		"youtrack":         {parseYouTrack([]byte(`{"action":"updated","issue":{"idReadable":"OPS-44","updated":1796119200000,"state":"Open"}}`)), at, "Open"},
		"youtrack, object": {parseYouTrack([]byte(`{"action":"resolved","issue":{"idReadable":"OPS-44","resolved":1796119200000,"updated":1,"state":{"name":"Fixed"}}}`)), at, "Fixed"},
		"youtrack, none":   {parseYouTrack([]byte(`{"issue":{"idReadable":"OPS-44","state":null}}`)), 0, ""},
	} {
		if c.n == nil || c.n.StateAt != c.at || c.n.State != c.state {
			t.Errorf("%s: %+v, want %d %q", name, c.n, c.at, c.state)
		}
	}
}
