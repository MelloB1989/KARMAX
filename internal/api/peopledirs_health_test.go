package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// `karmax memory people import --undo` goes by this.
func TestTheHealthReportSaysHowPeopleDirsRuns(t *testing.T) {
	for set, want := range map[string]string{"": "off", "shadow": "shadow", "on": "on"} {
		t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", set)
		srv := &Server{}
		srv.SetLoopHealth(func() (any, error) { return nil, nil })
		rec := httptest.NewRecorder()
		srv.handleLoopHealth(rec, httptest.NewRequest("GET", "/api/loops/health", nil))
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["memory_people_dirs"] != want {
			t.Errorf("%q: %v, want %s (%v)", set, got["memory_people_dirs"], want, err)
		}
	}
}
