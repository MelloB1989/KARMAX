package fleetctl

import (
	"reflect"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestRequestFlags(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	in, _, err := requestOf([]string{"owner", "--kind", "approval", "--choice", "yes=Do it", "--choice", "no=Leave it", "--reason", "no", "--danger", "yes",
		"--about", "pr:shop#7@abc123", "--deadline", "2h", "Delete the old table?\nIt is empty."}, now)
	want := fleetapi.RequestAdd{To: "owner", Kind: "approval", Title: "Delete the old table?", Body: "It is empty.", Deadline: now.Add(2 * time.Hour),
		Choices: []fleetapi.RequestChoice{{ID: "yes", Label: "Do it", Danger: true}, {ID: "no", Label: "Leave it", NeedsReason: true}},
		About:   &fleetapi.RequestAbout{Type: "pr", Ref: "shop#7", Version: "abc123"}}
	if err != nil || !reflect.DeepEqual(in, want) {
		t.Errorf("%+v %v\nwant %+v", in, err, want)
	}
	for _, bad := range [][]string{{"owner", "no kind"}, {"owner", "--kind", "question"}, {"owner", "--kind", "question", "--reason", "x", "text"}, {"owner", "--kind", "question", "--danger", "x", "text"},
		{"owner", "--kind", "question", "--choice", "a", "--suggest", "x", "text"}, {"owner", "--kind", "question", "--choice", "a", "--why", "x", "text"}} {
		if _, _, err := requestOf(bad, now); err == nil {
			t.Errorf("%v is taken", bad)
		}
	}
	in, _, err = requestOf([]string{"owner", "--kind", "question", "--choice", "a=A", "--choice", "b=B", "--suggest", "b", "--why", "it is nearer", "Which?"}, now)
	if err != nil || in.Choices[0].Suggested || in.Choices[1] != (fleetapi.RequestChoice{ID: "b", Label: "B", Suggested: true, Why: "it is nearer"}) {
		t.Errorf("a suggestion: %+v %v", in, err)
	}
}

func TestARequestOfTheFleetNamesNobody(t *testing.T) {
	for _, args := range [][]string{{"--kind", "fleet", "One more build host"}, {"operator", "--kind", "fleet", "One more build host"}} {
		in, _, err := requestOf(args, time.Now())
		if err != nil || in.To != "" || in.Title != "One more build host" || in.Kind != fleetapi.RequestFleet {
			t.Errorf("%v: %+v %v", args, in, err)
		}
	}
	if _, _, err := requestOf([]string{"--kind", "fleet"}, time.Now()); err == nil {
		t.Error("no words are taken")
	}
}
