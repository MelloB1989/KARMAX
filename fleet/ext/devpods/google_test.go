package devpods

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	madeUpRefresh = "made-up-refresh-0123456789"
	madeUpSecret  = "made-up-secret-0123456789"
	readDrive     = "https://www.googleapis.com/auth/drive.readonly"
)

// madeUpGoogle answers as Google's token endpoint and tokeninfo do, with what
// token and info say, and puts itself in the place of Google's two addresses.
func madeUpGoogle(t *testing.T, token, info func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	g := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Method != http.MethodPost {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/token":
			token(w, r)
		case "/tokeninfo":
			if strings.Contains(r.Form.Encode(), "made-up-refresh") || strings.Contains(r.Form.Encode(), "made-up-secret") {
				t.Error("tokeninfo was given the refresh token or the client secret")
			}
			info(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.Close)
	roots := x509.NewCertPool()
	roots.AddCert(g.Certificate())
	oldToken, oldInfo, oldRoots := googleToken, googleInfo, googleRoots
	googleToken, googleInfo, googleRoots = g.URL+"/token", g.URL+"/tokeninfo", &tls.Config{RootCAs: roots}
	t.Cleanup(func() { googleToken, googleInfo, googleRoots = oldToken, oldInfo, oldRoots })
	return g
}

func grants(scope string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Form.Get("access_token") != "made-up-access" {
			http.Error(w, `{"error":"invalid_token"}`, http.StatusBadRequest)
			return
		}
		w.Write([]byte(`{"scope":"` + scope + `","expires_in":"3599"}`))
	}
}

func trades(t *testing.T) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != madeUpRefresh ||
			r.Form.Get("client_secret") != madeUpSecret || r.Form.Get("client_id") != "made-up.apps.example.com" {
			t.Errorf("the token endpoint got %d fields that are not the file's", len(r.Form))
		}
		w.Write([]byte(`{"access_token":"made-up-access","expires_in":3599,"token_type":"Bearer"}`))
	}
}

func signIn(context.Context) ([]byte, error) {
	return []byte(`{"type":"authorized_user","client_id":"made-up.apps.example.com","client_secret":"` + madeUpSecret + `","refresh_token":"` + madeUpRefresh + `"}`), nil
}

var driveOffer = Offered{Kind: Google, Set: map[string]string{"drive": "read"}}

// leaks says whether err gives away anything of the sign-in.
func leaks(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "made-up-") || strings.Contains(err.Error(), "example.com"))
}

func TestGoogle(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://192.0.2.1:9") // no proxy is asked
	madeUpGoogle(t, trades(t), grants("openid "+readDrive+" https://www.googleapis.com/auth/userinfo.email"))
	a, err := GoogleFrom(signIn, readDrive)(t.Context(), driveOffer)
	if err != nil || a.Values["token"] != "made-up-access" || len(a.Values) != 1 {
		t.Fatalf("%v %v", a.Values, err)
	}
	if a.Expires == nil || time.Until(*a.Expires) > time.Hour || time.Until(*a.Expires) < 59*time.Minute {
		t.Errorf("expires %v", a.Expires)
	}
}

// What gws's own login asks for beside the scopes passes.
func TestGoogleAsGwsSignsIn(t *testing.T) {
	madeUpGoogle(t, trades(t), grants("openid https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/userinfo.profile "+readDrive))
	if a, err := GoogleFrom(signIn, readDrive)(t.Context(), driveOffer); err != nil || a.Values["token"] != "made-up-access" {
		t.Fatal(a.Values, err)
	}
}

func TestGoogleRefuses(t *testing.T) {
	for _, c := range []struct {
		name, scope, want string
	}{
		{"more scopes", readDrive + " https://www.googleapis.com/auth/drive", "opens more than drive (https://www.googleapis.com/auth/drive)"},
		{"gmail beside", "openid " + readDrive + " https://mail.google.com/", "opens more than drive"},
		{"no drive", "openid email profile", "does not open drive at all"},
		{"nothing", "", "does not open drive at all"},
	} {
		t.Run(c.name, func(t *testing.T) {
			madeUpGoogle(t, trades(t), grants(c.scope))
			a, err := GoogleFrom(signIn, readDrive)(t.Context(), driveOffer)
			if err == nil || a.Values != nil || !strings.Contains(err.Error(), c.want) || leaks(err) {
				t.Errorf("%v %v", a.Values, err)
			}
		})
	}
}

func TestGoogleSignIn(t *testing.T) {
	answer := func(status int, body string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			w.Write([]byte(body))
		}
	}
	for _, c := range []struct {
		name  string
		token func(http.ResponseWriter, *http.Request)
		want  string
	}{
		{"revoked", answer(400, `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`), "signed out or revoked"},
		{"refused", answer(401, `{"error":"invalid_client","error_description":"made-up-secret-0123456789"}`), "(401 invalid_client)"},
		{"odd code", answer(400, `{"error":"made-up-refresh-0123456789"}`), "(400 )"},
		{"no expiry", answer(200, `{"access_token":"made-up-access"}`), "no access token that expires"},
		{"no token", answer(200, `{"expires_in":3599}`), "no access token that expires"},
		{"not json", answer(502, `made-up-secret-0123456789`), "cannot be read (502)"},
		{"redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://192.0.2.1/steal", http.StatusTemporaryRedirect)
		}, "redirect (307), which is not followed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			madeUpGoogle(t, c.token, grants(readDrive))
			a, err := GoogleFrom(signIn, readDrive)(t.Context(), driveOffer)
			if err == nil || a.Values != nil || !strings.Contains(err.Error(), c.want) || leaks(err) {
				t.Errorf("%v %v", a.Values, err)
			}
		})
	}

	t.Run("longer than an hour", func(t *testing.T) {
		madeUpGoogle(t, answer(200, `{"access_token":"made-up-access","expires_in":86400}`), grants(readDrive))
		a, err := GoogleFrom(signIn, readDrive)(t.Context(), driveOffer)
		if err != nil || time.Until(*a.Expires) > MostHeld {
			t.Errorf("%v %v", a.Expires, err)
		}
	})
	t.Run("far too long", func(t *testing.T) {
		madeUpGoogle(t, answer(200, `{"access_token":"made-up-access","expires_in":9223372036854775807}`), grants(readDrive))
		a, err := GoogleFrom(signIn, readDrive)(t.Context(), driveOffer)
		if err != nil || time.Until(*a.Expires) > MostHeld || time.Until(*a.Expires) < MostHeld-time.Minute {
			t.Errorf("%v %v", a.Expires, err)
		}
	})
	t.Run("offline", func(t *testing.T) {
		madeUpGoogle(t, trades(t), grants(readDrive)).Close()
		_, err := GoogleFrom(signIn, readDrive)(t.Context(), driveOffer)
		if err == nil || !strings.Contains(err.Error(), "offline") || leaks(err) {
			t.Errorf("%v", err)
		}
	})
	t.Run("slow", func(t *testing.T) {
		hold := make(chan struct{})
		defer close(hold)
		madeUpGoogle(t, func(http.ResponseWriter, *http.Request) { <-hold }, grants(readDrive))
		old := googleWait
		defer func() { googleWait = old }()
		googleWait = 100 * time.Millisecond
		begun := time.Now()
		if _, err := GoogleFrom(signIn, readDrive)(t.Context(), driveOffer); err == nil || time.Since(begun) > 5*time.Second || leaks(err) {
			t.Errorf("%v after %v", err, time.Since(begun))
		}
	})
	t.Run("not https", func(t *testing.T) {
		g := madeUpGoogle(t, trades(t), grants(readDrive))
		googleToken = strings.Replace(g.URL, "https:", "http:", 1) + "/token"
		if _, err := GoogleFrom(signIn, readDrive)(t.Context(), driveOffer); err == nil || !strings.Contains(err.Error(), "https") {
			t.Errorf("%v", err)
		}
	})
	t.Run("a stranger's certificate", func(t *testing.T) {
		madeUpGoogle(t, trades(t), grants(readDrive))
		googleRoots = nil // the system's, which do not know the made-up one
		if _, err := GoogleFrom(signIn, readDrive)(t.Context(), driveOffer); err == nil || leaks(err) {
			t.Errorf("%v", err)
		}
	})
}

func TestGoogleLogin(t *testing.T) {
	madeUpGoogle(t, trades(t), grants(readDrive))
	failed := errors.New("the sign-in command failed")
	if _, err := GoogleFrom(func(context.Context) ([]byte, error) { return nil, failed }, readDrive)(t.Context(), driveOffer); !errors.Is(err, failed) {
		t.Errorf("%v", err)
	}
	var given []byte
	for _, file := range []string{
		`{"client_id":"made-up.apps.example.com","refresh_token":"made-up-refresh-0123456789"}`,
		`{"client_id":"made-up.apps.example.com","client_secret":"made-up-secret-\u0030","refresh_token":"made-up-refresh-0123456789"}`,
		`made-up-secret-0123456789`,
		``,
	} {
		_, err := GoogleFrom(func(context.Context) ([]byte, error) { given = []byte(file); return given, nil }, readDrive)(t.Context(), driveOffer)
		if err == nil || !strings.Contains(err.Error(), "authorized_user") || leaks(err) {
			t.Errorf("%q: %v", file, err)
		}
	}
	GoogleFrom(func(context.Context) ([]byte, error) { given, _ = signIn(nil); return given, nil }, readDrive)(t.Context(), driveOffer)
	if strings.Trim(string(given), "\x00") != "" {
		t.Error("the sign-in was not overwritten")
	}
}
