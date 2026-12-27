package attach

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Object is what a store holds, or is to hold, under a key. SHA256 is hex; ""
// is a store that does not say.
type Object struct {
	Size   int64
	Type   string
	SHA256 string
}

// Signed is a request that whoever has it may make until Expires.
type Signed struct {
	URL     string
	Headers map[string]string
	Expires time.Time
}

// Store keeps the bytes. An object that is not there is ErrMissing; any other
// error is a store that cannot be used now.
type Store interface {
	SignPut(ctx context.Context, key string, o Object, ttl time.Duration) (Signed, error)
	// SignGet has the store send the object as o.Type, and under name.
	SignGet(ctx context.Context, key, name, typ string, ttl time.Duration) (Signed, error)
	Head(ctx context.Context, key string) (Object, error)
	Get(ctx context.Context, key string) (io.ReadCloser, error)
}

// ErrMissing is an object the store does not have, or does not show: without
// the right to list a bucket S3 answers 403 for both.
var ErrMissing = errors.New("the store does not have it")

// ErrLogin is a store, or the command for its login, that refuses fleetd itself.
var ErrLogin = errors.New("the store refuses fleetd's login")

// Credentials are a key of AWS; Expires is zero for one that stays.
type Credentials struct {
	ID, Secret, Token string
	Expires           time.Time
}

// renewBefore is how long before they expire credentials are asked for again.
const renewBefore = 10 * time.Minute

// credentials asks for keys and holds them while they are good.
type credentials struct {
	ask func(ctx context.Context) (Credentials, error)
	now func() time.Time

	mu  sync.Mutex
	has Credentials
}

func (c *credentials) get(ctx context.Context) (Credentials, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.has.ID != "" && (c.has.Expires.IsZero() || c.has.Expires.Sub(now) > renewBefore) {
		return c.has, nil
	}
	got, err := c.ask(ctx)
	if err != nil {
		if c.has.ID != "" && c.has.Expires.Sub(now) > time.Minute {
			return c.has, nil // good for a moment yet
		}
		return Credentials{}, fmt.Errorf("%w: %w", ErrLogin, err)
	}
	if !got.Expires.IsZero() && !got.Expires.After(now) {
		return Credentials{}, fmt.Errorf("%w: it has expired already", ErrLogin)
	}
	c.has = got
	return got, nil
}

// drop forgets keys that the store refused: the next request asks for new ones.
func (c *credentials) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.has = Credentials{}
}

// fromCommand runs a command that prints the JSON of AWS's credential_process.
// Neither its output nor its errors are repeated: they may hold a key.
func fromCommand(argv []string) func(context.Context) (Credentials, error) {
	return func(ctx context.Context) (Credentials, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.WaitDelay = time.Second
		out, err := cmd.Output()
		if err != nil {
			var e *exec.ExitError
			if errors.As(err, &e) {
				return Credentials{}, fmt.Errorf("%s ended with %d", argv[0], e.ExitCode())
			}
			return Credentials{}, err
		}
		return parseCredentials(out)
	}
}

func parseCredentials(b []byte) (Credentials, error) {
	var v struct {
		Version         int
		AccessKeyId     string
		SecretAccessKey string
		SessionToken    string
		Expiration      string
	}
	if json.Unmarshal(bytes.TrimSpace(b), &v) != nil {
		return Credentials{}, errors.New("the command printed no JSON")
	}
	if v.Version != 1 || v.AccessKeyId == "" || v.SecretAccessKey == "" {
		return Credentials{}, errors.New("the command printed no credentials of Version 1")
	}
	c := Credentials{ID: v.AccessKeyId, Secret: v.SecretAccessKey, Token: v.SessionToken}
	if v.Expiration != "" {
		at, err := time.Parse(time.RFC3339, v.Expiration)
		if err != nil {
			return Credentials{}, errors.New("the command's Expiration is no RFC 3339 time")
		}
		c.Expires = at
	}
	return c, nil
}

// CredentialsOf is where keys come from: the command, else the environment's,
// else what the AWS CLI finds (a profile, a role, SSO).
func CredentialsOf(command []string, profile string) func(context.Context) (Credentials, error) {
	if len(command) > 0 {
		return fromCommand(command)
	}
	if id, secret := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"); profile == "" && id != "" && secret != "" {
		return func(context.Context) (Credentials, error) {
			return Credentials{ID: id, Secret: secret, Token: os.Getenv("AWS_SESSION_TOKEN")}, nil
		}
	}
	argv := []string{"aws", "configure", "export-credentials", "--format", "process"}
	if profile != "" {
		argv = append(argv, "--profile", profile)
	}
	return fromCommand(argv)
}

// S3 is a bucket of S3, or of a server that speaks as it does.
type S3 struct {
	Bucket, Region string
	// Endpoint is another server, http://127.0.0.1:9000; the bucket is then in the path.
	Endpoint string
	Client   *http.Client
	Now      func() time.Time
	creds    *credentials
}

// NewS3 is a bucket, read and written with what ask answers.
func NewS3(bucket, region, endpoint string, ask func(context.Context) (Credentials, error)) *S3 {
	s := &S3{Bucket: bucket, Region: region, Endpoint: strings.TrimRight(endpoint, "/"), Now: time.Now,
		// A redirect is a bucket of another region: following it would only fail elsewhere.
		Client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	s.creds = &credentials{ask: ask, now: func() time.Time { return s.Now() }}
	return s
}

// escape is a string as AWS's signature has it in a URL.
func escape(s string, slash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("-_.~", c) >= 0 || slash && c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func mac(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))
	return h.Sum(nil)
}

// place is the URL of the bucket's host, and the path of a key there.
func (s *S3) place(key string) (scheme, host, path string, err error) {
	if s.Endpoint != "" {
		u, err := url.Parse(s.Endpoint)
		if err != nil {
			return "", "", "", err
		}
		return u.Scheme, u.Host, escape(strings.TrimRight(u.Path, "/")+"/"+s.Bucket+"/"+key, true), nil
	}
	host = "s3." + s.Region + ".amazonaws.com"
	if strings.HasPrefix(s.Region, "cn-") {
		host += ".cn"
	}
	if strings.Contains(s.Bucket, ".") { // its certificate has one level
		return "https", host, escape("/"+s.Bucket+"/"+key, true), nil
	}
	return "https", s.Bucket + "." + host, escape("/"+key, true), nil
}

// sign makes a URL of Signature Version 4 that carries its own signature.
func (s *S3) sign(ctx context.Context, method, key string, headers, query map[string]string, ttl time.Duration) (string, time.Time, error) {
	c, err := s.creds.get(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	scheme, host, path, err := s.place(key)
	if err != nil {
		return "", time.Time{}, err
	}
	now := s.Now().UTC()
	if !c.Expires.IsZero() { // no URL outlives the key it is signed with
		ttl = min(ttl, c.Expires.Sub(now))
	}
	ttl = max(ttl.Truncate(time.Second), time.Second)
	return scheme + "://" + host + path + "?" + presign(c, s.Region, method, host, path, headers, query, now, ttl), now.Add(ttl), nil
}

// presign is a URL's query with its signature; path is escaped already.
func presign(c Credentials, region, method, host, path string, headers, query map[string]string, now time.Time, ttl time.Duration) string {
	day, at := now.Format("20060102"), now.Format("20060102T150405Z")
	scope := day + "/" + region + "/s3/aws4_request"
	h := map[string]string{"host": host}
	for k, v := range headers {
		h[strings.ToLower(k)] = strings.TrimSpace(v)
	}
	names := slices.Sorted(maps.Keys(h))
	q := map[string]string{"X-Amz-Algorithm": "AWS4-HMAC-SHA256", "X-Amz-Credential": c.ID + "/" + scope, "X-Amz-Date": at,
		"X-Amz-Expires": strconv.Itoa(int(ttl / time.Second)), "X-Amz-SignedHeaders": strings.Join(names, ";")}
	if c.Token != "" {
		q["X-Amz-Security-Token"] = c.Token
	}
	maps.Copy(q, query)
	var pairs []string
	for k, v := range q {
		pairs = append(pairs, escape(k, false)+"="+escape(v, false))
	}
	slices.Sort(pairs)
	asked := strings.Join(pairs, "&")
	var canon strings.Builder
	fmt.Fprintf(&canon, "%s\n%s\n%s\n", method, path, asked)
	for _, n := range names {
		fmt.Fprintf(&canon, "%s:%s\n", n, h[n])
	}
	fmt.Fprintf(&canon, "\n%s\nUNSIGNED-PAYLOAD", strings.Join(names, ";"))
	sum := sha256.Sum256([]byte(canon.String()))
	k := mac(mac(mac(mac([]byte("AWS4"+c.Secret), day), region), "s3"), "aws4_request")
	return asked + "&X-Amz-Signature=" + hex.EncodeToString(mac(k, "AWS4-HMAC-SHA256\n"+at+"\n"+scope+"\n"+hex.EncodeToString(sum[:])))
}

// SignPut signs the size and the checksum too: the store takes these bytes
// and no others.
func (s *S3) SignPut(ctx context.Context, key string, o Object, ttl time.Duration) (Signed, error) {
	sum, err := hex.DecodeString(o.SHA256)
	if err != nil {
		return Signed{}, err
	}
	headers := map[string]string{"Content-Type": o.Type, "x-amz-checksum-sha256": base64.StdEncoding.EncodeToString(sum)}
	signed := map[string]string{"content-length": strconv.FormatInt(o.Size, 10)} // an HTTP client sends it by itself
	for k, v := range headers {
		signed[k] = v
	}
	u, until, err := s.sign(ctx, http.MethodPut, key, signed, nil, ttl)
	return Signed{URL: u, Headers: headers, Expires: until}, err
}

func (s *S3) SignGet(ctx context.Context, key, name, typ string, ttl time.Duration) (Signed, error) {
	how := "attachment"
	if shownInline(typ) {
		how = "inline"
	}
	u, until, err := s.sign(ctx, http.MethodGet, key, nil, map[string]string{
		"response-content-type":        typ,
		"response-content-disposition": how + "; filename*=UTF-8''" + escape(name, false),
	}, ttl)
	return Signed{URL: u, Expires: until}, err
}

// do makes a request of fleetd's own; the caller closes the body.
func (s *S3) do(ctx context.Context, method, key string, headers map[string]string) (*http.Response, error) {
	u, _, err := s.sign(ctx, method, key, headers, nil, 5*time.Minute)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, errors.New("the store's address is no URL")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		if e := (*url.Error)(nil); errors.As(err, &e) {
			err = e.Err // without the URL, which is signed
		}
		return nil, err
	}
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
		return resp, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrMissing
	}
	if method == http.MethodHead { // its answer has no body to say why
		again, err := s.do(ctx, http.MethodGet, key, map[string]string{"range": "bytes=0-0"})
		if err == nil {
			again.Body.Close()
			err = fmt.Errorf("the store answered %d", resp.StatusCode)
		}
		return nil, err
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	code := ""
	if m := errorCode.FindSubmatch(b); m != nil {
		code = string(m[1])
	}
	switch {
	case code == "NoSuchKey", resp.StatusCode == http.StatusForbidden && code == "AccessDenied":
		return nil, fmt.Errorf("%w (%s)", ErrMissing, code)
	case resp.StatusCode == http.StatusForbidden, code == "ExpiredToken", code == "InvalidToken", code == "TokenRefreshRequired":
		s.creds.drop()
		return nil, fmt.Errorf("%w: %d %s", ErrLogin, resp.StatusCode, code)
	}
	return nil, fmt.Errorf("the store answered %d %s", resp.StatusCode, code)
}

// errorCode is why S3 refuses, in the XML it answers with.
var errorCode = regexp.MustCompile(`<Code>([A-Za-z0-9.]{1,64})</Code>`)

func (s *S3) Head(ctx context.Context, key string) (Object, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := s.do(ctx, http.MethodHead, key, map[string]string{"x-amz-checksum-mode": "ENABLED"})
	if err != nil {
		return Object{}, err
	}
	resp.Body.Close()
	o := Object{Size: resp.ContentLength, Type: resp.Header.Get("Content-Type")}
	if b, err := base64.StdEncoding.DecodeString(cmp.Or(resp.Header.Get("x-amz-checksum-sha256"), "-")); err == nil && len(b) == sha256.Size {
		o.SHA256 = hex.EncodeToString(b)
	}
	return o, nil
}

func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	resp, err := s.do(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}
