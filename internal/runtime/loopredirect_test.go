package runtime

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/broker"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A host a loop was granted must not lead it to one it was not.
func TestALoopsRedirectNeedsTheHostGrantToo(t *testing.T) {
	t.Setenv("KARMAX_ALLOW_PRIVATE_HTTP", "true")
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, strings.Replace("http://"+r.Host, "127.0.0.1", "localhost", 1)+"/end", http.StatusFound)
		case "/here":
			http.Redirect(w, r, "/end", http.StatusFound)
		case "/end":
			hits++
			_, _ = w.Write([]byte("fetched"))
		}
	}))
	defer srv.Close()
	if err := db.SaveGrant(store.Grant{Subject: broker.LoopSubject("feed"), Capability: store.CapHTTP, Value: "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	k := &loopKit{rt: &KarmaxRuntime{broker: broker.New(db, zap.NewNop()), log: zap.NewNop()}, loopName: "feed"}
	if _, _, err := k.HTTP(t.Context(), "", srv.URL+"/away", nil, ""); !broker.IsDenied(err) || hits != 0 {
		t.Errorf("%v, %d hits; want the broker's refusal", err, hits)
	}
	if body, code, err := k.HTTP(t.Context(), "", srv.URL+"/here", nil, ""); err != nil || code != 200 || body != "fetched" {
		t.Errorf("within the granted host: %q %d %v", body, code, err)
	}
}
