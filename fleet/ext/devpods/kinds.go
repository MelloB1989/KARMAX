package devpods

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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

// What any Google sign-in may also open: who the person is, and no data.
var googleIdentity = []string{"openid", "email", "profile",
	"https://www.googleapis.com/auth/userinfo.email", "https://www.googleapis.com/auth/userinfo.profile"}

// GoogleFrom is the kind Google. login gives an authorized_user file
// ({"client_id", "client_secret", "refresh_token"}) of the person's own machine.
// GoogleFrom trades it at Google for an access token, and hands that over only
// if Google says that it opens no more than scopes (and who the person is), and
// at least one of them. Neither the refresh token nor the client secret leaves
// this function: not in an error, nor anywhere but the request to Google.
func GoogleFrom(login func(ctx context.Context) ([]byte, error), scopes ...string) Kind {
	allowed := append(slices.Clone(googleIdentity), scopes...)
	return func(ctx context.Context, o Offered) (Answer, error) {
		file, err := login(ctx)
		defer clear(file)
		if err != nil {
			return Answer{}, err
		}
		token, expires, err := googleRefresh(ctx, file)
		if err != nil {
			return Answer{}, err
		}
		granted, err := googleScopes(ctx, token)
		if err != nil {
			return Answer{}, err
		}
		services := cmp.Or(strings.Join(slices.Sorted(maps.Keys(o.Set)), ", "), "what is offered")
		if more := slices.DeleteFunc(slices.Clone(granted), func(g string) bool { return slices.Contains(allowed, g) }); len(more) > 0 {
			return Answer{}, fmt.Errorf("this Google sign-in opens more than %s (%s): sign in again with %s alone", services, strings.Join(more, " "), strings.Join(scopes, " "))
		}
		if !slices.ContainsFunc(granted, func(g string) bool { return slices.Contains(scopes, g) }) {
			return Answer{}, fmt.Errorf("this Google sign-in does not open %s at all: sign in again with %s", services, strings.Join(scopes, " "))
		}
		return Answer{Expires: &expires, Values: map[string]string{"token": token}}, nil
	}
}

// googleRefresh trades an authorized_user file for an access token. The
// request is made of bytes that are overwritten after it.
func googleRefresh(ctx context.Context, file []byte) (string, time.Time, error) {
	var raw struct {
		ClientID     json.RawMessage `json:"client_id"`
		ClientSecret json.RawMessage `json:"client_secret"`
		RefreshToken json.RawMessage `json:"refresh_token"`
	}
	err := json.Unmarshal(file, &raw)
	defer func() { clear(raw.ClientID); clear(raw.ClientSecret); clear(raw.RefreshToken) }()
	id, secret, refresh := plainString(raw.ClientID), plainString(raw.ClientSecret), plainString(raw.RefreshToken)
	if err != nil || id == nil || secret == nil || refresh == nil {
		return "", time.Time{}, errors.New("the Google sign-in is no authorized_user file with client_id, client_secret and refresh_token")
	}
	// Made large enough at once: growing would leave a copy behind.
	body := make([]byte, 0, 3*(len(id)+len(secret)+len(refresh))+100)
	body = append(body, "grant_type=refresh_token&client_id="...)
	body = formEscape(body, id)
	body = append(body, "&client_secret="...)
	body = formEscape(body, secret)
	body = append(body, "&refresh_token="...)
	body = formEscape(body, refresh)
	defer clear(body)
	out, status, err := googlePost(ctx, googleToken, body)
	defer clear(out)
	if err != nil {
		return "", time.Time{}, err
	}
	var got struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
	}
	if json.Unmarshal(out, &got) != nil {
		return "", time.Time{}, fmt.Errorf("Google's answer to the sign-in cannot be read (%d)", status)
	}
	switch {
	case got.Error == "invalid_grant":
		return "", time.Time{}, errors.New("Google refused the sign-in (invalid_grant): it was signed out or revoked; sign in to Google again on this computer")
	case status != http.StatusOK || got.Error != "":
		return "", time.Time{}, fmt.Errorf("Google refused the sign-in (%d %s)", status, codeOnly(got.Error))
	case got.AccessToken == "" || got.ExpiresIn <= 0:
		return "", time.Time{}, errors.New("Google gave no access token that expires")
	}
	// Capped before it is multiplied, which a very large one would overflow.
	return got.AccessToken, time.Now().Add(time.Duration(min(got.ExpiresIn, int64(MostHeld/time.Second))) * time.Second), nil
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
		Scope string `json:"scope"`
	}
	if status != http.StatusOK || json.Unmarshal(out, &info) != nil {
		return nil, fmt.Errorf("Google did not say what the token opens (%d)", status)
	}
	return strings.Fields(info.Scope), nil
}

// googlePost posts a form to one of Google's two addresses: over https, through
// no proxy, following no redirect, and for 15 seconds at the most. Its errors
// say nothing of the request.
func googlePost(ctx context.Context, address string, body []byte) ([]byte, int, error) {
	if !strings.HasPrefix(address, "https://") {
		return nil, 0, errors.New("Google is reached over https alone")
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
		return nil, 0, errors.New("the request to Google cannot be made")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, errors.New("Google cannot be reached: is this computer offline?")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 3 {
		return nil, resp.StatusCode, fmt.Errorf("Google answered with a redirect (%d), which is not followed", resp.StatusCode)
	}
	// Room for all of it at once: growing would leave a copy of the token behind.
	read := bytes.NewBuffer(make([]byte, 0, mostOut+bytes.MinRead))
	_, err = read.ReadFrom(io.LimitReader(resp.Body, mostOut))
	out := read.Bytes()
	if err != nil {
		return nil, resp.StatusCode, errors.New("Google's answer broke off: is this computer offline?")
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
