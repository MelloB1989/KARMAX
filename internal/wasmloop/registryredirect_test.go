package wasmloop

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestARegistrysRedirectIsChecked(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away" + IndexFile: // from here on this machine is off limits again
			os.Setenv("KARMAX_ALLOW_PRIVATE_HTTP", "false")
			http.Redirect(w, r, "/end", http.StatusFound)
		case "/here" + IndexFile:
			http.Redirect(w, r, "/end", http.StatusFound)
		case "/end":
			hits++
			_, _ = w.Write([]byte(`{"version":1}`))
		}
	}))
	defer srv.Close()
	for path, ok := range map[string]bool{"/away": false, "/here": true} {
		hits = 0
		t.Setenv("KARMAX_ALLOW_PRIVATE_HTTP", "true")
		t.Setenv("KARMAX_REGISTRY", srv.URL+path)
		_, err := NewClient().Index(t.Context())
		if (err == nil) != ok || (hits == 1) != ok || !ok && !strings.Contains(err.Error(), "redirect refused") {
			t.Errorf("%s: %v, %d hits", path, err, hits)
		}
	}
}
