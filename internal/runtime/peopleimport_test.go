package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
)

func TestLinkedWhatsAppAsksEveryBridge(t *testing.T) {
	bridge := func(status string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/status" {
				t.Errorf("%s %s", r.Method, r.URL.Path)
			}
			fmt.Fprint(w, status)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	spoken := bridge(`{"user_jid":"15550000099:4@s.whatsapp.net","user_lid":"888000222:4@lid"}`)
	t.Setenv("KARMAX_WA_LISTEN", "home="+bridge(`{"user_jid":"15550000098@s.whatsapp.net"}`)+",old="+bridge(`{}`))
	ids, silent := linkedWhatsApp(context.Background(), spoken, os.Getenv)
	if want := []string{"15550000099:4@s.whatsapp.net", "888000222:4@lid", "15550000098@s.whatsapp.net"}; !slices.Equal(ids, want) {
		t.Errorf("ids %v, want %v", ids, want)
	}
	if want := []string{"home (its @lid)", "old"}; !slices.Equal(silent, want) {
		t.Errorf("silent %v, want %v", silent, want)
	}
}
