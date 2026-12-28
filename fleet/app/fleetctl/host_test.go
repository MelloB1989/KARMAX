package fleetctl

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestHostAddSendsTheSpecAndRmsExitCodeSaysWhatIsLeft(t *testing.T) {
	var added fleetapi.HostRequest
	var drains []string
	codes := map[string]int{"gone": 200, "busy": http.StatusConflict, "yaml": http.StatusUnprocessableEntity}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "POST":
			_ = json.NewDecoder(r.Body).Decode(&added)
			w.Write([]byte("{}"))
		case "DELETE":
			drains = append(drains, r.URL.Query().Get("drain"))
			w.WriteHeader(codes[filepath.Base(r.URL.Path)])
			w.Write([]byte(`{"error":"why"}`))
		}
	}))
	defer srv.Close()
	t.Setenv("FLEETD_URL", srv.URL)
	t.Setenv("FLEET_TOKEN", "full")
	old := hostSlice
	hostSlice = 10 * time.Millisecond
	defer func() { hostSlice = old }()

	spec := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(spec, []byte(`{"ssh":"ubuntu@spot-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := hostAdd([]string{"spot-1", "--spec", spec, "--until", "2027-01-02T03:04:05Z"}); err != nil {
		t.Fatal(err)
	}
	if added.Name != "spot-1" || string(added.Spec) != `{"ssh":"ubuntu@spot-1"}` || !added.Until.Equal(time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("sent %+v", added)
	}
	if err := hostAdd([]string{"spot-1", "--spec", spec}); err == nil {
		t.Error("added without --until")
	}

	if err := hostRm([]string{"gone", "--drain", "0s"}); err != nil || len(drains) != 1 || drains[0] != "0s" {
		t.Errorf("gone: %v, asked %v", err, drains)
	}
	drains = nil
	var ec exitCode
	if err := hostRm([]string{"busy", "--drain", "30ms"}); !errors.As(err, &ec) || ec.code != 4 {
		t.Errorf("busy: %v", err)
	}
	if len(drains) < 2 {
		t.Errorf("a long drain is one request: %v", drains)
	}
	for _, d := range drains {
		if d == "0s" {
			t.Errorf("a drain that waits asked to stop the jobs: %v", drains)
		}
	}
	if err := hostRm([]string{"yaml"}); err == nil || errors.As(err, &ec) {
		t.Errorf("fleet.yaml's: %v", err)
	}
}
