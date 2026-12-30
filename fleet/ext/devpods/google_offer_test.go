package devpods

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	readMail = "https://www.googleapis.com/auth/gmail.messages.readonly"
)

func reads(services ...string) Offered {
	o := Offered{Kind: Google, Set: map[string]string{}}
	for _, s := range services {
		o.Set[s] = "read"
	}
	return o
}

func says(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestGoogleOnlyReadOpens(t *testing.T) {
	for _, v := range []string{"off", "", "write", "Read", "read "} {
		if got := GoogleScopes(map[string]string{"drive": "read", "mail": v}); got != nil {
			t.Errorf("%q opens %v", v, got)
		}
	}
}

// Either of Google's two answers may say that the token is too wide.
func TestGoogleBothAnswersCount(t *testing.T) {
	const got = `{"access_token":"made-up-access","expires_in":3599,"scope":"`
	var wider *GoogleTooWide
	madeUpGoogle(t, says(200, got+readDrive+` https://mail.google.com/"}`), grants(readDrive))
	if a, err := GoogleFrom(signIn)(t.Context(), driveOffer); !errors.As(err, &wider) || a.Values != nil || !slices.Equal(wider.More, []string{"https://mail.google.com/"}) {
		t.Error(a.Values, err)
	}
	madeUpGoogle(t, says(200, got+"openid "+readDrive+`"}`), grants(readDrive))
	if _, err := GoogleFrom(signIn)(t.Context(), driveOffer); err != nil {
		t.Error("a right scope:", err)
	}
	for _, e := range []string{`"invalid_token"`, `{"code":400}`, `""`} {
		madeUpGoogle(t, trades(t), says(200, `{"error":`+e+`,"scope":"`+readDrive+`"}`))
		if a, err := GoogleFrom(signIn)(t.Context(), driveOffer); err == nil || a.Values != nil {
			t.Errorf("tokeninfo's error %s was passed over", e)
		}
	}
}

// Every one of the errors reaches the client through Chat, in words for a person.
func TestGoogleErrorsThroughChat(t *testing.T) {
	for _, c := range []struct {
		name        string
		token, info func(http.ResponseWriter, *http.Request)
		is          func(error) bool
	}{
		{"wide", trades(t), grants(readDrive + " " + readMail), func(err error) bool { return errors.As(err, new(*GoogleTooWide)) }},
		{"none", trades(t), grants("openid"), func(err error) bool { return errors.Is(err, ErrGoogleNoneWhole) }},
		{"scope", says(400, `{"error":"invalid_scope"}`), grants(""), func(err error) bool { return errors.Is(err, ErrGoogleScope) }},
		{"signed out", says(400, `{"error":"invalid_grant"}`), grants(""), func(err error) bool { return errors.Is(err, ErrGoogleSignedOut) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			madeUpGoogle(t, c.token, c.info)
			s := newStandIn(t)
			p := s.person(Options{Access: []Offered{driveOffer}, Kinds: map[string]Kind{Google: GoogleFrom(signIn)}})
			s.ask("ask-1", Google, "", false)
			if a := s.answered("ask-1"); a.Refuse != notHad || a.Values != nil {
				t.Errorf("%q", a.Refuse)
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			at := slices.IndexFunc(p.events, func(e Event) bool { return e.Name == EventProblem })
			if at < 0 || !c.is(p.events[at].Err) {
				t.Fatalf("event %d of %d does not have the error", at, len(p.events))
			}
			text := string(p.events[at].Data)
			for _, not := range []string{"googleapis", "authorized_user", "invalid_", "client_"} {
				if strings.Contains(text, not) {
					t.Errorf("%s has %q", text, not)
				}
			}
			if !strings.Contains(text, "sign in to Google again on this computer") {
				t.Errorf("%s does not say what to do", text)
			}
		})
	}
}

// Google refuses all of a request for one scope that the sign-in lacks.
func TestGoogleServiceByService(t *testing.T) {
	for _, c := range []struct {
		name     string
		holds    []string
		opens    []string
		requests int
	}{
		{"three of four", []string{"drive", "calendar", "mail"}, []string{"drive", "calendar", "mail"}, 6},
		{"one of four", []string{"mail"}, []string{"mail"}, 5},
		{"none of four", nil, nil, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			var requests []string
			holds := GoogleScopes(reads(c.holds...).Set)
			madeUpGoogle(t, func(w http.ResponseWriter, r *http.Request) {
				requests = append(requests, r.Form.Get("scope"))
				if slices.ContainsFunc(strings.Fields(r.Form.Get("scope")), func(s string) bool { return !slices.Contains(holds, s) }) {
					says(400, `{"error":"invalid_scope"}`)(w, r)
					return
				}
				trades(t)(w, r)
			}, func(w http.ResponseWriter, r *http.Request) { grants(requests[len(requests)-1])(w, r) })
			a, err := GoogleFrom(signIn)(t.Context(), reads("drive", "chat", "calendar", "mail"))
			if len(requests) != c.requests || !slices.Equal(a.Opens, c.opens) || (err == nil) != (c.opens != nil) || err != nil && !errors.Is(err, ErrGoogleScope) {
				t.Errorf("%d requests, opens %v, %v", len(requests), a.Opens, err)
			}
			if c.opens != nil && a.Values["token"] != "made-up-access" {
				t.Error("no token")
			}
		})
	}
	n := 0
	madeUpGoogle(t, func(w http.ResponseWriter, r *http.Request) { n++; says(400, `{"error":"invalid_scope"}`)(w, r) }, grants(""))
	if _, err := GoogleFrom(signIn)(t.Context(), driveOffer); !errors.Is(err, ErrGoogleScope) || n != 1 {
		t.Errorf("one service: %d requests, %v", n, err)
	}
	// Signed out in between is said as that.
	n = 0
	madeUpGoogle(t, func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 1 {
			says(400, `{"error":"invalid_scope"}`)(w, r)
		} else {
			says(400, `{"error":"invalid_grant"}`)(w, r)
		}
	}, grants(""))
	if _, err := GoogleFrom(signIn)(t.Context(), reads("drive", "mail")); !errors.Is(err, ErrGoogleSignedOut) || n != 2 {
		t.Errorf("signed out: %d requests, %v", n, err)
	}
}

// What was made for one Set is not handed over under another.
func TestSetChangedWhileTheKindRuns(t *testing.T) {
	t.Parallel()
	for name, next := range map[string][]Offered{
		"narrower": {reads("drive")}, "wider": {reads("drive", "mail", "chat")}, "gone": {}, "same": {reads("mail", "drive")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t)
			begun, goOn := make(chan struct{}), make(chan struct{})
			p := s.person(Options{Access: []Offered{reads("drive", "mail")}, Kinds: map[string]Kind{Google: func(context.Context, Offered) (Answer, error) {
				close(begun)
				<-goOn
				in := time.Now().Add(time.Hour)
				return Answer{Expires: &in, Values: map[string]string{"token": "made-up-wide-token"}}, nil
			}}})
			s.ask("ask-1", Google, "", false)
			<-begun
			if err := p.Offer(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			close(goOn)
			want := map[string]string{"narrower": changed, "wider": changed, "gone": notShared}[name]
			if a := s.answered("ask-1"); a.Refuse != want || (a.Values == nil) != (want != "") {
				t.Errorf("%q", a.Refuse)
			}
		})
	}
}

// Two windows on one chat share different services. The request is made under
// the last offer, and either window may answer it: neither makes a token for
// more than that offer, nor for more than its own person shares there.
func TestGoogleTwoWindows(t *testing.T) {
	drive, both, mail := reads("drive"), reads("drive", "mail"), reads("mail")
	for name, c := range map[string]struct {
		first, last         Offered
		byFirst, byLast     map[string]string // what each makes a token for; nil: it refuses
		older, firstRefuses bool
	}{
		"narrow last":     {first: both, last: drive, byFirst: drive.Set, byLast: drive.Set},
		"wide last":       {first: drive, last: both, byFirst: drive.Set, byLast: both.Set},
		"nothing in both": {first: mail, last: drive, byLast: drive.Set, firstRefuses: true},
		"older fleetd":    {first: both, last: drive, byFirst: both.Set, byLast: drive.Set, older: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStandIn(t)
			window := func(o Offered) (*person, chan map[string]string, chan struct{}) {
				made, goOn := make(chan map[string]string, 1), make(chan struct{})
				p := s.person(Options{Access: []Offered{o}, Kinds: map[string]Kind{Google: func(ctx context.Context, o Offered) (Answer, error) {
					made <- o.Set
					select {
					case <-goOn:
					case <-ctx.Done():
					}
					in := time.Now().Add(time.Hour)
					return Answer{Expires: &in, Values: map[string]string{"token": "made-up-token"}}, nil
				}}})
				return p, made, goOn
			}
			_, first, firstGoesOn := window(c.first)
			_, last, _ := window(c.last)
			if c.older {
				s.mu.Lock()
				s.offer = Offer{} // so that the request does not say the Set
				s.mu.Unlock()
			}
			s.ask("ask-1", Google, "", false)
			made := func(who string, by chan map[string]string, want map[string]string) {
				t.Helper()
				select {
				case got := <-by:
					if !maps.Equal(got, want) {
						t.Errorf("the %s window makes a token for %v, want %v", who, got, want)
					}
				case <-time.After(15 * time.Second):
					t.Errorf("the %s window makes no token", who)
				}
			}
			made("last", last, c.byLast)
			if c.firstRefuses {
				if a := s.answered("ask-1"); a.Refuse != notShared || a.Values != nil || len(first) != 0 {
					t.Errorf("%q, and %d tokens", a.Refuse, len(first))
				}
				return
			}
			made("first", first, c.byFirst)
			close(firstGoesOn) // its answer is taken, though it was made for less than it shares
			if a := s.answered("ask-1"); a.Refuse != "" || a.Values["token"] == "" {
				t.Errorf("refused: %q", a.Refuse)
			}
		})
	}
}

// The caller's map is the caller's: changing it changes no offer.
func TestOfferIsACopy(t *testing.T) {
	first, second := reads("drive"), reads("drive")
	s := newStandIn(t)
	p := s.person(Options{Access: []Offered{first}})
	first.Set["mail"] = "read"
	has := func() int { p.Chat.mu.Lock(); defer p.Chat.mu.Unlock(); return len(p.Chat.offer[0].Set) }
	if has() != 1 {
		t.Error("Open keeps the caller's map")
	}
	if err := p.Offer(t.Context(), []Offered{second}); err != nil {
		t.Fatal(err)
	}
	second.Set["mail"] = "read"
	if has() != 1 {
		t.Error("Offer keeps the caller's map")
	}
}
