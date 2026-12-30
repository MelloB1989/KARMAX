package devpods

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// Kind answers a request for one kind of access on the person's machine; o is
// the entry as it was offered. An Answer with Refuse gives the model that
// reason. The text of an error is shown to the person alone, as an
// EventProblem, and must have no value in it.
type Kind func(ctx context.Context, o Offered) (Answer, error)

var builtIn = map[string]Kind{GitHub: GitHubToken, AWS: AWSKeys}

// GitHubToken is the token of the person's gh.
func GitHubToken(ctx context.Context, _ Offered) (Answer, error) {
	out, err := Run(ctx, "gh", "auth", "token")
	if err != nil {
		return Answer{}, err
	}
	token := strings.TrimSpace(string(out))
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return Answer{}, errors.New("gh gave no token: is it signed in (gh auth login)?")
	}
	return Answer{Values: map[string]string{"token": token}}, nil
}

// AWSKeys are short-lived keys of a profile of the person's aws.
func AWSKeys(ctx context.Context, o Offered) (Answer, error) {
	return awsProcess(ctx, "aws", "configure", "export-credentials", "--profile", o.Name, "--format", "process")
}

// AWSFrom is AWSKeys by another command, which prints what AWS's
// credential_process does. command gets the profile's name.
func AWSFrom(command func(profile string) []string) Kind {
	return func(ctx context.Context, o Offered) (Answer, error) {
		argv := command(o.Name)
		if len(argv) == 0 {
			return Answer{}, errors.New("no command is set for AWS")
		}
		return awsProcess(ctx, argv[0], argv[1:]...)
	}
}

func awsProcess(ctx context.Context, name string, args ...string) (Answer, error) {
	out, err := Run(ctx, name, args...)
	if err != nil {
		return Answer{}, err
	}
	var k struct {
		AccessKeyId, SecretAccessKey, SessionToken string
		Expiration                                 time.Time
	}
	if json.Unmarshal(out, &k) != nil || k.AccessKeyId == "" || k.SecretAccessKey == "" {
		return Answer{}, fmt.Errorf("%s gave no AWS keys", name) // never its output
	}
	if k.SessionToken == "" || k.Expiration.IsZero() {
		return Answer{}, errors.New("the keys of this profile do not expire, and such keys are never handed over")
	}
	if !k.Expiration.After(time.Now()) {
		return Answer{}, errors.New("the keys of this profile have expired: sign in again")
	}
	return Answer{Expires: &k.Expiration, Values: map[string]string{
		"access_key_id": k.AccessKeyId, "secret_access_key": k.SecretAccessKey, "session_token": k.SessionToken}}, nil
}

const (
	runWait = 30 * time.Second
	mostOut = 64 << 10
)

// Run runs a command for a Kind, without a shell and for 30 seconds at the
// most, and returns what it prints. An error never has any of that in it.
func Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, runWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second // for what it started and left behind
	var out capped
	cmd.Stdout = &out
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("%s did not answer in time", name)
	case errors.Is(err, exec.ErrNotFound):
		return nil, fmt.Errorf("%s is not installed", name)
	case errors.As(err, &exit):
		return nil, fmt.Errorf("%s failed (%s): try it in a terminal, you may have to sign in again", name, exit.ProcessState)
	case err != nil:
		return nil, fmt.Errorf("%s could not be run", name)
	}
	return out.b.Bytes(), nil
}

// capped keeps what a command prints, up to a size.
type capped struct{ b bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if c.b.Len()+len(p) > mostOut {
		return 0, errors.New("too much output")
	}
	if c.b.Cap() == 0 {
		c.b.Grow(mostOut) // at once: growing would leave a copy behind
	}
	return c.b.Write(p)
}

// Google's own two addresses, and nothing else: no setting and no environment
// variable changes them, as the refresh token and the client secret go to the
// first. Only this package's tests put a made-up server here.
var (
	googleToken = "https://oauth2.googleapis.com/token"
	googleInfo  = "https://oauth2.googleapis.com/tokeninfo"
	googleRoots *tls.Config // a test's; nil is the system's
)

var googleWait = 15 * time.Second // a test waits less

// GoogleService is a key of a google offer's Set, and the scopes that its
// value "read" opens: the smallest that read, so that no token of the kind can
// send, write, delete or share.
type GoogleService struct {
	Key    string
	Scopes []string
}

// GoogleServices is the one table of them, in the order in which they are
// shown. Another service is one more line.
var GoogleServices = []GoogleService{
	{"drive", []string{"https://www.googleapis.com/auth/drive.readonly"}}, // Docs, Sheets and Slides too
	{"chat", []string{"https://www.googleapis.com/auth/chat.messages.readonly", "https://www.googleapis.com/auth/chat.spaces.readonly",
		"https://www.googleapis.com/auth/chat.memberships.readonly"}},
	{"calendar", []string{"https://www.googleapis.com/auth/calendar.events.readonly", "https://www.googleapis.com/auth/calendar.calendarlist.readonly"}},
	{"mail", []string{"https://www.googleapis.com/auth/gmail.messages.readonly"}}, // messages, threads, attachments; no labels, no settings
}

// GoogleTooWide is GoogleFrom's error for a token that opens more than was
// asked for: nothing is handed over. More is what it opens beyond, as scopes: for
// a program, and not in the words for the person.
type GoogleTooWide struct{ More []string }

func (e *GoogleTooWide) Error() string {
	return "Google gave more access than this chat is offered, so nothing was handed over: try again, and if it stays so, sign in to Google again on this computer"
}

// GoogleFrom's other errors that a client can tell apart, with errors.Is. What it
// gives says more than these: which services, and what to do.
var (
	ErrGoogleNoneWhole = errors.New("the Google sign-in opens none of the offered services whole")
	ErrGoogleScope     = errors.New("the Google sign-in does not hold what is offered") // Google's invalid_scope
	ErrGoogleSignedOut = errors.New("the Google sign-in was signed out or revoked")     // Google's invalid_grant
)

// googleError is one of those three, in words for the person.
type googleError struct {
	is   error
	text string
}

func (e *googleError) Error() string { return e.text }
func (e *googleError) Unwrap() error { return e.is }

// GoogleScopes is what the keys of set open, in the table's order; nil if one
// of them is not in it, or has another value than "read".
func GoogleScopes(set map[string]string) []string {
	var scopes []string
	for _, s := range GoogleServices {
		if _, ok := set[s.Key]; ok {
			scopes = append(scopes, s.Scopes...)
		}
	}
	for key, v := range set {
		if v != "read" || !slices.ContainsFunc(GoogleServices, func(s GoogleService) bool { return s.Key == key }) {
			return nil
		}
	}
	return scopes
}

// What any Google sign-in may also open: who the person is, and no data.
var googleIdentity = []string{"openid", "email", "profile",
	"https://www.googleapis.com/auth/userinfo.email", "https://www.googleapis.com/auth/userinfo.profile"}

// GoogleFrom is the kind Google. login gives an authorized_user file
// ({"client_id", "client_secret", "refresh_token"}) of the person's own machine,
// whose sign-in may hold more than one chat is offered. GoogleFrom trades it at
// Google for an access token of the scopes of the offered services alone
// (GoogleScopes of the offer's Set), and asks Google's tokeninfo what the token
// opens. One that opens more (beside who the person is), by either
// answer of Google's, is a *GoogleTooWide.
// One that opens less, as the person did not tick all at the sign-in, is
// handed over with Answer.Opens: the services that it opens whole. When
// Google refuses to give all of them together, it is asked for each once, and
// then for those that it gives. scopes, if
// any, are the most that an offer may ask for. Neither the refresh token nor
// the client secret leaves this function: not in an error, nor anywhere but
// the request to Google.
func GoogleFrom(login func(ctx context.Context) ([]byte, error), scopes ...string) Kind {
	return func(ctx context.Context, o Offered) (Answer, error) {
		asked := GoogleScopes(o.Set)
		if len(asked) == 0 {
			return Answer{}, errors.New("this chat is offered no Google service that can be read: choose at least one to share, or stop sharing Google")
		}
		if len(scopes) > 0 && slices.ContainsFunc(asked, func(s string) bool { return !slices.Contains(scopes, s) }) {
			return Answer{}, errors.New("this chat is offered a Google service that this program does not give: share less of Google with it")
		}
		file, err := login(ctx)
		defer clear(file)
		if err != nil {
			return Answer{}, err
		}
		got, asked, err := googleTrade(ctx, file, o.Set)
		if err != nil {
			return Answer{}, err
		}
		granted, err := googleScopes(ctx, got.token)
		if err != nil {
			return Answer{}, err
		}
		allowed := append(slices.Clone(googleIdentity), asked...)
		// The token's own answer may leave its scopes out; when they are there, they count too.
		if more := slices.DeleteFunc(append(slices.Clone(granted), got.scopes...), func(g string) bool { return slices.Contains(allowed, g) }); len(more) > 0 {
			slices.Sort(more)
			return Answer{}, &GoogleTooWide{More: slices.Compact(more)}
		}
		var opens []string
		for _, s := range GoogleServices {
			if _, ok := o.Set[s.Key]; ok && !slices.ContainsFunc(s.Scopes, func(sc string) bool { return !slices.Contains(granted, sc) }) {
				opens = append(opens, s.Key)
			}
		}
		if len(opens) == 0 {
			return Answer{}, &googleError{ErrGoogleNoneWhole, "the Google sign-in on this computer does not allow all that is needed to read " + googleNames(o.Set) +
				": sign in to Google again on this computer and tick everything it asks for"}
		}
		a := Answer{Expires: &got.expires, Values: map[string]string{"token": got.token}}
		if len(opens) < len(o.Set) {
			a.Opens = opens
		}
		return a, nil
	}
}

// googleNames are the services of set, in the table's order, for a person to read.
func googleNames(set map[string]string) string {
	var names []string
	for _, s := range GoogleServices {
		if _, ok := set[s.Key]; ok {
			names = append(names, "Google "+strings.ToUpper(s.Key[:1])+s.Key[1:])
		}
	}
	return strings.Join(names, ", ")
}

// googleTrade gives a token for the services of set, and the scopes that it was
// asked for. Google refuses the whole request when the sign-in lacks one scope
// of it: then each service is asked for once, and those that Google gives
// together. With four services that is six requests at the most.
func googleTrade(ctx context.Context, file []byte, set map[string]string) (googleGot, []string, error) {
	all := GoogleScopes(set)
	got, err := googleRefresh(ctx, file, all)
	if !errors.Is(err, ErrGoogleScope) {
		return got, all, err
	}
	refused := &googleError{ErrGoogleScope, "the Google sign-in on this computer does not allow what this chat is offered (" + googleNames(set) +
		"): sign in to Google again on this computer and tick all that you share, or share less"}
	if len(set) == 1 {
		return googleGot{}, nil, refused
	}
	var given []string
	services := 0
	for _, s := range GoogleServices {
		if _, ok := set[s.Key]; !ok {
			continue
		}
		one, err := googleRefresh(ctx, file, s.Scopes)
		if errors.Is(err, ErrGoogleScope) {
			continue
		} else if err != nil {
			return googleGot{}, nil, err
		}
		got, given = one, append(given, s.Scopes...)
		services++
	}
	if services > 1 { // the token of a single one is there already
		got, err = googleRefresh(ctx, file, given)
		if err != nil && !errors.Is(err, ErrGoogleScope) {
			return googleGot{}, nil, err
		}
	}
	if services == 0 || services > 1 && err != nil {
		return googleGot{}, nil, refused
	}
	return got, given, nil
}

// googleGot is what Google's token endpoint gave.
type googleGot struct {
	token   string
	scopes  []string // as that answer says; none if it does not
	expires time.Time
}

// googleRefresh trades an authorized_user file for an access token. The
// request is made of bytes that are overwritten after it.
func googleRefresh(ctx context.Context, file []byte, scopes []string) (googleGot, error) {
	var raw struct {
		ClientID     json.RawMessage `json:"client_id"`
		ClientSecret json.RawMessage `json:"client_secret"`
		RefreshToken json.RawMessage `json:"refresh_token"`
	}
	err := json.Unmarshal(file, &raw)
	defer func() { clear(raw.ClientID); clear(raw.ClientSecret); clear(raw.RefreshToken) }()
	id, secret, refresh := plainString(raw.ClientID), plainString(raw.ClientSecret), plainString(raw.RefreshToken)
	if err != nil || id == nil || secret == nil || refresh == nil {
		return googleGot{}, errors.New("the Google sign-in on this computer is not complete: sign in to Google again on this computer")
	}
	// Made large enough at once: growing would leave a copy behind. A scope
	// narrows the token to what is asked for, out of what the sign-in holds.
	scope := []byte(strings.Join(scopes, " "))
	body := make([]byte, 0, 3*(len(id)+len(secret)+len(refresh)+len(scope))+100)
	body = append(body, "grant_type=refresh_token&client_id="...)
	body = formEscape(body, id)
	body = append(body, "&client_secret="...)
	body = formEscape(body, secret)
	body = append(body, "&refresh_token="...)
	body = formEscape(body, refresh)
	body = append(body, "&scope="...)
	body = formEscape(body, scope)
	defer clear(body)
	out, status, err := googlePost(ctx, googleToken, body)
	defer clear(out)
	if err != nil {
		return googleGot{}, err
	}
	var got struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Scope       string `json:"scope"`
		Error       string `json:"error"`
	}
	if json.Unmarshal(out, &got) != nil {
		return googleGot{}, fmt.Errorf("Google's answer to the sign-in cannot be read (%d): try again in a few minutes", status)
	}
	switch {
	case got.Error == "invalid_scope":
		return googleGot{}, ErrGoogleScope // googleTrade has the words
	case got.Error == "invalid_grant":
		return googleGot{}, &googleError{ErrGoogleSignedOut, "Google does not accept the sign-in on this computer any more, as it was signed out or revoked: sign in to Google again on this computer"}
	case status != http.StatusOK || got.Error != "":
		return googleGot{}, fmt.Errorf("Google refused the sign-in (%d %s): try again, and if it stays so, sign in to Google again on this computer", status, codeOnly(got.Error))
	case got.AccessToken == "" || got.ExpiresIn <= 0:
		return googleGot{}, errors.New("Google gave no access token that expires: try again, and if it stays so, sign in to Google again on this computer")
	}
	// Capped before it is multiplied, which a very large one would overflow.
	return googleGot{got.AccessToken, strings.Fields(got.Scope),
		time.Now().Add(time.Duration(min(got.ExpiresIn, int64(MostHeld/time.Second))) * time.Second)}, nil
}

// googleScopes is what Google says that a token opens.
func googleScopes(ctx context.Context, token string) ([]string, error) {
	body := append([]byte("access_token="), token...)
	defer clear(body)
	out, status, err := googlePost(ctx, googleInfo, body)
	if err != nil {
		return nil, err
	}
	var info struct {
		Scope string          `json:"scope"`
		Error json.RawMessage `json:"error"` // of any form: with one, the rest counts for nothing
	}
	if status != http.StatusOK || json.Unmarshal(out, &info) != nil || len(info.Error) > 0 {
		return nil, fmt.Errorf("Google did not say what the access opens (%d), so nothing was handed over: try again in a few minutes", status)
	}
	return strings.Fields(info.Scope), nil
}

// googlePost posts a form to one of Google's two addresses: over https, through
// no proxy, following no redirect, and for 15 seconds at the most. Its errors
// say nothing of the request.
func googlePost(ctx context.Context, address string, body []byte) ([]byte, int, error) {
	if !strings.HasPrefix(address, "https://") {
		return nil, 0, errors.New("Google is reached over https alone: get a new version of this program")
	}
	ctx, cancel := context.WithTimeout(ctx, googleWait)
	defer cancel()
	client := &http.Client{
		Timeout:       googleWait,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{Proxy: nil, TLSClientConfig: googleRoots.Clone(), ForceAttemptHTTP2: true},
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return nil, 0, errors.New("the request to Google cannot be made: get a new version of this program")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, errors.New("Google cannot be reached: is this computer offline? Try again when it is online")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 3 {
		return nil, resp.StatusCode, fmt.Errorf("Google answered with a redirect (%d), which is not followed: try from another network", resp.StatusCode)
	}
	// Room for all of it at once: growing would leave a copy of the token behind.
	read := bytes.NewBuffer(make([]byte, 0, mostOut+bytes.MinRead))
	_, err = read.ReadFrom(io.LimitReader(resp.Body, mostOut))
	out := read.Bytes()
	if err != nil {
		return nil, resp.StatusCode, errors.New("Google's answer broke off: is this computer offline? Try again when it is online")
	}
	return out, resp.StatusCode, nil
}

// plainString is a JSON string without escapes, as a part of raw that can be
// overwritten; nil if it is none.
func plainString(raw json.RawMessage) []byte {
	if len(raw) < 3 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return nil
	}
	s := raw[1 : len(raw)-1]
	for _, c := range s {
		if c < ' ' || c > '~' || c == '\\' || c == '"' {
			return nil
		}
	}
	return s
}

// formEscape appends v as a value of a form.
func formEscape(out, v []byte) []byte {
	const hex = "0123456789ABCDEF"
	for _, c := range v {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-', c == '.', c == '_', c == '~':
			out = append(out, c)
		default:
			out = append(out, '%', hex[c>>4], hex[c&15])
		}
	}
	return out
}

// codeOnly is an OAuth error code, or nothing if it looks like anything else.
func codeOnly(code string) string {
	if len(code) > 40 || strings.ContainsFunc(code, func(r rune) bool { return (r < 'a' || r > 'z') && r != '_' }) {
		return ""
	}
	return code
}
