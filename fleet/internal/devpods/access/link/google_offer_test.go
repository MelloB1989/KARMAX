package link

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

func reads(services ...string) devpods.Offered {
	o := devpods.Offered{Kind: devpods.Google, Set: map[string]string{}}
	for _, s := range services {
		o.Set[s] = "read"
	}
	return o
}

func (w *world) offer(chat string, offer ...devpods.Offered) {
	w.t.Helper()
	if err := w.Offer(chat, "ann", offer); err != nil {
		w.t.Fatal(err)
	}
	synctest.Wait()
}

// google asks for a chat's token, which must take a question, and hands v over.
func (w *world) google(chat, v string) {
	w.t.Helper()
	got := w.get(chat, "google", "")
	synctest.Wait()
	if len(w.asked) != 1 {
		w.t.Fatalf("%s: %d questions, want 1", chat, len(w.asked))
	}
	a := <-w.asked
	if a.chat != chat {
		w.t.Fatalf("asked in the name of %s, not %s", a.chat, chat)
	}
	if err := w.Answer(chat, "ann", a.ID, googleToken(v, time.Hour)); err != nil {
		w.t.Fatal(err)
	}
	if r := <-got; string([]byte(r.Values["token"])) != v {
		w.t.Fatalf("%s: %q", chat, r.Refuse)
	}
	synctest.Wait()
}

// has says that a chat gets v without a question.
func (w *world) has(chat, kind, v string) {
	w.t.Helper()
	got := w.get(chat, kind, "")
	synctest.Wait()
	if len(w.asked) != 0 {
		w.t.Fatalf("%s was asked for %s again", chat, kind)
	}
	if r := <-got; string([]byte(r.Values["token"])) != v {
		w.t.Fatalf("%s: another token, or %q", chat, r.Refuse)
	}
}

func (w *world) refused(chat string) {
	w.t.Helper()
	if r := <-w.get(chat, "google", ""); r.Values != nil || !strings.Contains(r.Refuse, "does not offer google") {
		w.t.Fatalf("%s: %d values, %q", chat, len(r.Values), r.Refuse)
	}
}

const wideToken, narrowToken = "made-up-wide-token-0123", "made-up-narrow-token-0123"

func TestGoogleIsNeverShared(t *testing.T) {
	annAndBob(t, func(w *world) {
		gh := devpods.Offered{Kind: devpods.GitHub}
		w.offer("a1", gh, reads("drive", "mail"))
		w.offer("a2", gh, reads("drive"))
		w.google("a1", wideToken)
		if r := w.Access("a2").Record; len(r) != 0 { // nothing there that it may use
			w.t.Fatalf("%+v", r)
		}
		w.google("a2", narrowToken)
		w.has("a1", "google", wideToken)
		w.has("a2", "google", narrowToken)
		w.offer("a2", gh)
		w.refused("a2")
		w.has("a1", "google", wideToken)

		// The same Set, and both at once: still a question for each.
		w.Wipe("a1")
		w.offer("a2", gh, reads("drive", "mail"))
		first, second := w.get("a1", "google", ""), w.get("a2", "google", "")
		synctest.Wait()
		if len(w.asked) != 2 {
			w.t.Fatalf("%d questions for two chats", len(w.asked))
		}
		for range 2 {
			a := <-w.asked
			if err := w.Answer(a.chat, "ann", a.ID, googleToken("made-up-token-for-"+a.chat, time.Hour)); err != nil {
				w.t.Fatal(err)
			}
		}
		if one, two := <-first, <-second; string([]byte(one.Values["token"])) != "made-up-token-for-a1" || string([]byte(two.Values["token"])) != "made-up-token-for-a2" {
			w.t.Fatal("a chat got the other's token")
		}
		// A chat without google, while another's request is open.
		w.Wipe("a1")
		w.offer("a2", gh)
		first = w.get("a1", "google", "")
		synctest.Wait()
		w.refused("a2")
		_ = w.Answer("a1", "ann", (<-w.asked).ID, googleToken(wideToken, time.Hour))
		<-first
		for _, r := range w.Access("a2").Record {
			if r.Kind == devpods.Google && r.How == devpods.Shared {
				w.t.Fatalf("%+v", r)
			}
		}
	})
}

func TestANewSetForgetsTheToken(t *testing.T) {
	annAndBob(t, func(w *world) {
		gh := devpods.Offered{Kind: devpods.GitHub}
		wide := reads("drive", "mail")
		w.offer("a1", gh, wide)
		w.offer("a2", gh, wide)
		w.hand("a1", "ann", token)
		w.google("a2", narrowToken)
		for name, next := range map[string][]devpods.Offered{
			"narrower": {gh, reads("drive")}, "wider": {gh, reads("drive", "mail", "chat")}, "gone": {gh},
		} {
			w.offer("a1", gh, wide)
			w.google("a1", wideToken)
			w.offer("a1", gh, reads("mail", "drive")) // the same
			w.has("a1", "google", wideToken)
			before := w.holds("a1")
			w.offer("a1", next...)
			if n := w.holds("a1"); n != before-1 {
				w.t.Fatalf("%s: %d values are held, %d before", name, n, before)
			}
			w.has("a1", "github", token)
			w.has("a2", "google", narrowToken)
			if name == "gone" {
				w.refused("a1")
			}
		}
	})
}

// A client that comes back has said nothing yet: that is no new offer.
func TestAReconnectForgetsNothing(t *testing.T) {
	ann(t, func(w *world, leave func()) {
		w.offer("a", reads("drive", "mail"))
		w.google("a", wideToken)
		leave()
		synctest.Wait()
		defer w.Connect("a", "ann", "pc1")()
		synctest.Wait()
		w.offer("a", reads("drive", "mail"))
		w.has("a", "google", wideToken)
		w.offer("a") // an empty offer is one
		if n := w.holds("a"); n != 0 {
			w.t.Fatalf("%d values are held", n)
		}
	})
}
