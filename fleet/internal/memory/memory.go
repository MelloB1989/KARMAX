// Package memory reads the operator's long-term memory: the gitloom
// namespace the orchestrator keeps. fleetd holds the key and only ever reads
// with it — a gitloom key cannot be made read-only, so the client refuses
// to send it anywhere but the read routes (readOnly), and nothing it returns
// or fails with carries it. Saving is the orchestrator's: everyone else
// suggests (daemon.Suggest).
package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client searches one gitloom namespace.
type Client struct {
	URL       string // gitloom, e.g. http://127.0.0.1:8787
	Key       string // its Bearer key
	Namespace string
	// HTTP, when set, is the transport under readOnly; tests replace it.
	HTTP http.RoundTripper
}

// Memory is one memory a search found.
type Memory struct {
	Path    string   `json:"path"`
	Title   string   `json:"title,omitempty"`
	Topic   string   `json:"topic,omitempty"`
	Tier    string   `json:"tier,omitempty"`
	Content string   `json:"content"`
	Score   float64  `json:"score,omitempty"`
	Updated wireTime `json:"updated_at,omitzero"`
	// Support is how well this memory matches the question, when gitloom
	// says: Support*.
	Support string `json:"support,omitempty"`
}

// How well what was found matches the question, by gitloom's own judgement.
// "" is a server that does not judge.
const (
	SupportStrong = "strong"
	SupportWeak   = "weak" // related at best: read it as a lead, not an answer
	SupportNone   = "none" // nothing stored is close to the question
)

// wireTime is a memory's time as gitloom sends it: unix seconds, or RFC 3339
// (time_format=iso). It encodes as RFC 3339.
type wireTime time.Time

func (w *wireTime) UnmarshalJSON(b []byte) error {
	if s := string(b); s == "null" || s == `""` || s == "0" {
		*w = wireTime{}
		return nil
	}
	if n, err := strconv.ParseInt(string(b), 10, 64); err == nil {
		*w = wireTime(time.Unix(n, 0).UTC())
		return nil
	}
	var t time.Time
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	*w = wireTime(t.UTC())
	return nil
}

func (w wireTime) MarshalJSON() ([]byte, error) { return json.Marshal(time.Time(w)) }

// IsZero lets omitzero leave out a time gitloom did not give.
func (w wireTime) IsZero() bool { return time.Time(w).IsZero() }

// At is a memory that was not read from gitloom by this client.
func At(path, content string, score float64, updated time.Time) Memory {
	return Memory{Path: path, Content: content, Score: score, Updated: wireTime(updated)}
}

// Which memory a caller has.
const (
	AskedOperator = "operator" // the operator's own
	AskedShared   = "shared"   // what the fleet's company shares
	AskedProject  = "project"  // the notes of the project whose task an agent has, alone
)

// Result is a search's answer.
type Result struct {
	Namespace string `json:"namespace"`
	// Asked is AskedShared where the fleet has only the shared memory, else "".
	Asked    string   `json:"asked,omitempty"`
	Query    string   `json:"query"`
	Memories []Memory `json:"memories"`
	// Support is the answer's as a whole (Support*): an empty answer with
	// SupportNone was judged and found empty, not merely unmatched.
	Support string `json:"support,omitempty"`
}

// DefaultLimit and MaxLimit bound how many memories one search returns.
const DefaultLimit, MaxLimit = 5, 20

// charsPerHit is each memory's share of the content a search returns.
const charsPerHit = 1200

// Recall searches the namespace (GET /v1/retrieve).
func (c *Client) Recall(ctx context.Context, query string, limit int) (*Result, error) {
	if strings.TrimSpace(query) == "" {
		return nil, errors.New("memory: recall needs a query")
	}
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	q := url.Values{"namespace": {c.Namespace}, "q": {query}, "limit": {strconv.Itoa(limit)},
		// The orchestrator's own search asks the same way: the fused ranking
		// (unranked, hits tie at 1.0 and come back in path order), a share of
		// content per hit (whole files ran to 145 KB for five hits), and no
		// provenance, which is a git-log walk per memory.
		"rank": {"fused"}, "max_chars": {strconv.Itoa(min(max(limit*charsPerHit, 3000), 24000))}, "no_provenance": {"1"}}
	var res Result
	if err := c.get(ctx, "/v1/retrieve?"+q.Encode(), &res); err != nil {
		return nil, err
	}
	if res.Memories == nil {
		res.Memories = []Memory{}
	}
	res.Query, res.Namespace = query, c.Namespace
	return &res, nil
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(c.URL, "/")+path, nil)
	if err != nil {
		return c.scrub(fmt.Errorf("memory: %w", err))
	}
	next := c.HTTP
	if next == nil {
		next = http.DefaultTransport
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second, Transport: readOnly{key: c.Key, next: next}}).Do(req)
	if err != nil {
		return c.scrub(fmt.Errorf("memory: gitloom unreachable: %w", err))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return c.scrub(fmt.Errorf("memory: reading gitloom's answer: %w", err))
	}
	// Whatever gitloom says goes to agents: not the key, wherever it is.
	raw = bytes.ReplaceAll(raw, []byte(c.Key), []byte(redacted))
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		msg := resp.Status
		if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
			msg = fmt.Sprintf("%d %s", resp.StatusCode, e.Error.Message)
		}
		return c.scrub(fmt.Errorf("memory: gitloom said %s", msg))
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return c.scrub(fmt.Errorf("memory: gitloom's answer (%d bytes) does not read: %w", len(raw), err))
	}
	return nil
}

const redacted = "[redacted]"

// scrub takes the key out of an error, wherever a library put it.
func (c *Client) scrub(err error) error {
	if c.Key == "" || !strings.Contains(err.Error(), c.Key) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), c.Key, redacted))
}

// readRoutes are the only requests the key goes out with.
var readRoutes = map[string]bool{"/v1/retrieve": true, "/v1/memories": true}

// readOnly sets the key on a GET of a read route and refuses every other
// request: whatever calls the client, fleetd never writes to gitloom.
type readOnly struct {
	key  string
	next http.RoundTripper
}

func (t readOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet || !readRoutes[r.URL.Path] {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, fmt.Errorf("memory: %s %s is not a read route; fleetd only reads gitloom", r.Method, r.URL.Path)
	}
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.key)
	return t.next.RoundTrip(r)
}
