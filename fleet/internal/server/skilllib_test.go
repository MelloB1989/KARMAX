package server

import (
	"slices"
	"strings"
	"testing"
)

func TestAGuestRunGivesNoSkillsAndNoProjectsLibrary(t *testing.T) {
	f, h, _ := tailnetSetup(t)
	for _, body := range []string{
		`{"brief":"x","project":"shop"}`,
		`{"brief":"x","skills":["postgres"]}`,
		`{"brief":"x","project":"shop","skills":["postgres"]}`,
	} {
		if rec := tdo(t, h, "POST", "/v1/run", friendIP, "", body); rec.Code != 403 || !strings.Contains(rec.Body.String(), "operator's side") {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if len(f.runs) != 0 {
		t.Fatalf("reached the fleet: %+v", f.runs)
	}
	_, api := setup(t)
	if rec := do(t, api, "POST", "/v1/run", "relay", `{"brief":"x","skills":["postgres"]}`); rec.Code != 403 {
		t.Errorf("relay: %d %s", rec.Code, rec.Body)
	}

	f2, api2 := setup(t)
	if rec := do(t, api2, "POST", "/v1/run", "full", `{"brief":"x","project":"shop","skills":["postgres","go-service"]}`); rec.Code != 200 {
		t.Fatalf("full: %d %s", rec.Code, rec.Body)
	}
	if len(f2.runs) != 1 || f2.runs[0].Project != "shop" || !slices.Equal(f2.runs[0].Skills, []string{"postgres", "go-service"}) || !f2.runs[0].AdminWork {
		t.Errorf("full's run: %+v", f2.runs)
	}
}

func TestAProjectsLibraryIsTheFullScopesOnly(t *testing.T) {
	_, api := setup(t)
	for _, c := range []struct{ method, path string }{
		{"GET", "/v1/projects/shop/skills"},
		{"POST", "/v1/projects/shop/skills"},
		{"DELETE", "/v1/projects/shop/skills/postgres"},
	} {
		for _, tok := range []string{"relay", "console"} {
			if rec := do(t, api, c.method, c.path, tok, ""); rec.Code != 403 && rec.Code != 401 {
				t.Errorf("%s %s as %s: %d %s", c.method, c.path, tok, rec.Code, rec.Body)
			}
		}
	}
}
