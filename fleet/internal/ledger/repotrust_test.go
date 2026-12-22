package ledger

import (
	"reflect"
	"testing"
)

func TestRepoTrustIsKeptAndReplaced(t *testing.T) {
	t.Parallel()
	db := open(t)
	if _, ok, err := db.RepoTrusted("/code/app/.git"); ok || err != nil {
		t.Fatalf("before: %v %v", ok, err)
	}
	tr := RepoTrust{Repo: "/code/app/.git", Files: map[string]string{"config": "aa"}, Keys: []string{"config: user.name=t"}, By: "operator", At: t0}
	if err := db.TrustRepo(tr); err != nil {
		t.Fatal(err)
	}
	tr.Files["config"] = "bb"
	if err := db.TrustRepo(tr); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.RepoTrusted("/code/app/.git")
	if err != nil || !ok || !reflect.DeepEqual(got.Files, tr.Files) || !reflect.DeepEqual(got.Keys, tr.Keys) || !got.At.Equal(t0) {
		t.Fatalf("got %+v %v %v", got, ok, err)
	}
	if all, err := db.RepoTrusts(); err != nil || len(all) != 1 {
		t.Fatalf("all = %+v %v", all, err)
	}
}
