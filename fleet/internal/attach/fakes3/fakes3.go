// Package fakes3 is a bucket of S3 for tests: it takes what is signed for it
// and refuses the rest, as S3 does.
package fakes3

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The bucket, and the one key it knows.
const (
	Bucket, Region = "made-up-bucket", "ap-south-1"
	ID, Secret     = "AKIDEXAMPLE", "made-up-secret"
)

// Object is one that was put.
type Object struct {
	Body []byte
	Type string
}

// Server is the bucket; set its fields with Set.
type Server struct {
	*httptest.Server
	mu      sync.Mutex
	objects map[string]Object
	asked   []string

	Now         func() time.Time
	Down        bool   // it answers 503
	Refuse      string // the code of a 403 for everybody: ExpiredToken
	NoChecksums bool   // it says none in HEAD
}

// New is an empty bucket.
func New(t testing.TB) *Server {
	s := &Server{objects: map[string]Object{}, Now: time.Now}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// Set changes the server with its lock held.
func (s *Server) Set(f func(*Server)) { s.mu.Lock(); defer s.mu.Unlock(); f(s) }

// Objects are those there now, by key.
func (s *Server) Objects() map[string]Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]Object{}
	for k, v := range s.objects {
		out[k] = v
	}
	return out
}

// Replace has another body under every key, as nobody could put it.
func (s *Server) Replace(body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, o := range s.objects {
		o.Body = body
		s.objects[k] = o
	}
}

// Asked are the methods of the requests so far.
func (s *Server) Asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.asked...)
}

func sum(key []byte, v string) []byte {
	h := hmac.New(sha256.New, key)
	io.WriteString(h, v)
	return h.Sum(nil)
}

// signed checks the query's signature over the request as it came.
func (s *Server) signed(r *http.Request) string {
	q := r.URL.Query()
	at, err := time.Parse("20060102T150405Z", q.Get("X-Amz-Date"))
	if err != nil {
		return "AccessDenied"
	}
	ttl, _ := strconv.Atoi(q.Get("X-Amz-Expires"))
	if s.Now().After(at.Add(time.Duration(ttl) * time.Second)) {
		return "AccessDenied"
	}
	cred := strings.Split(q.Get("X-Amz-Credential"), "/")
	if len(cred) != 5 || cred[0] != ID || cred[2] != Region {
		return "InvalidAccessKeyId"
	}
	var pairs, heads []string
	for k, vs := range q {
		if k != "X-Amz-Signature" {
			enc := func(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "+", "%20") }
			pairs = append(pairs, enc(k)+"="+enc(vs[0]))
		}
	}
	sort.Strings(pairs)
	names := strings.Split(q.Get("X-Amz-SignedHeaders"), ";")
	for _, n := range names {
		v := r.Header.Get(n)
		switch n {
		case "host":
			v = r.Host
		case "content-length":
			v = strconv.FormatInt(r.ContentLength, 10)
		}
		heads = append(heads, n+":"+v+"\n")
	}
	canon := strings.Join([]string{r.Method, r.URL.EscapedPath(), strings.Join(pairs, "&"), strings.Join(heads, ""), strings.Join(names, ";"), "UNSIGNED-PAYLOAD"}, "\n")
	c := sha256.Sum256([]byte(canon))
	key := sum(sum(sum(sum([]byte("AWS4"+Secret), cred[1]), cred[2]), "s3"), "aws4_request")
	want := hex.EncodeToString(sum(key, "AWS4-HMAC-SHA256\n"+q.Get("X-Amz-Date")+"\n"+strings.Join(cred[1:], "/")+"\n"+hex.EncodeToString(c[:])))
	if want != q.Get("X-Amz-Signature") {
		return "SignatureDoesNotMatch"
	}
	return ""
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, r.Method)
	fail := func(code int, why string) {
		w.WriteHeader(code)
		fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", why)
	}
	key, ok := strings.CutPrefix(r.URL.Path, "/"+Bucket+"/")
	switch why := s.signed(r); {
	case s.Down:
		fail(503, "SlowDown")
		return
	case s.Refuse != "":
		fail(403, s.Refuse)
		return
	case !ok:
		fail(404, "NoSuchBucket")
		return
	case why != "":
		fail(403, why)
		return
	}
	o, there := s.objects[key]
	switch r.Method {
	case http.MethodPut:
		h := sha256.Sum256(body)
		if err != nil || int64(len(body)) != r.ContentLength {
			fail(400, "IncompleteBody")
			return
		}
		if r.Header.Get("x-amz-checksum-sha256") != base64.StdEncoding.EncodeToString(h[:]) {
			fail(400, "BadDigest")
			return
		}
		s.objects[key] = Object{Body: body, Type: r.Header.Get("Content-Type")}
	case http.MethodGet, http.MethodHead:
		if !there { // as to one who may not list the bucket
			fail(403, "AccessDenied")
			return
		}
		w.Header().Set("Content-Type", o.Type)
		w.Header().Set("Content-Length", strconv.Itoa(len(o.Body)))
		if d := r.URL.Query().Get("response-content-disposition"); d != "" {
			w.Header().Set("Content-Disposition", d)
		}
		if !s.NoChecksums && r.Header.Get("x-amz-checksum-mode") == "ENABLED" {
			h := sha256.Sum256(o.Body)
			w.Header().Set("x-amz-checksum-sha256", base64.StdEncoding.EncodeToString(h[:]))
		}
		if r.Method == http.MethodGet {
			_, _ = w.Write(o.Body)
		}
	default:
		fail(405, "MethodNotAllowed")
	}
}
