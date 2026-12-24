package work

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

// StatePut is the body of a write to GitLoom's /v1/state. Times are Unix
// milliseconds, 0 for never.
type StatePut struct {
	Boundary              string
	Value                 json.RawMessage
	ExpiresAt, PurgeAfter int64
}

// StateRemote is a row as GitLoom has it. Times are Unix milliseconds, 0 for
// never.
type StateRemote struct {
	Key                   string
	Version               int64
	Value                 json.RawMessage
	ExpiresAt, PurgeAfter int64
}

// UnmarshalJSON reads GitLoom's row, whose times are RFC 3339 or null.
func (r *StateRemote) UnmarshalJSON(b []byte) error {
	var v struct {
		Key        string          `json:"key"`
		Version    int64           `json:"version"`
		Value      json.RawMessage `json:"value"`
		ExpiresAt  *time.Time      `json:"expires_at"`
		PurgeAfter *time.Time      `json:"purge_after"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*r = StateRemote{Key: v.Key, Version: v.Version, Value: v.Value}
	if v.ExpiresAt != nil {
		r.ExpiresAt = v.ExpiresAt.UnixMilli()
	}
	if v.PurgeAfter != nil {
		r.PurgeAfter = v.PurgeAfter.UnixMilli()
	}
	return nil
}

// StateClient is the part of /v1/state the copier needs. An error it does not
// recognise means "try again later".
type StateClient interface {
	// Put creates the row when ifVersion is 0 and otherwise replaces that
	// version. It answers the new version.
	Put(ctx context.Context, key string, ifVersion int64, p StatePut) (int64, error)
	// List pages through live rows in key order; next is "" at the end.
	List(ctx context.Context, prefix, after string, limit int) (rows []StateRemote, next string, err error)
}

var (
	// ErrStateMissing: GitLoom has no row under that key.
	ErrStateMissing = errors.New("work: GitLoom has no such state row")
	// ErrStateOld: this GitLoom has no /v1/state.
	ErrStateOld = errors.New("work: this GitLoom has no state table")
	// ErrStateConfig: GitLoom refuses the namespace, so every row alike. The
	// copy waits, as in an outage, for the setting to be put right.
	ErrStateConfig = errors.New("work: GitLoom does not accept the state namespace; check its setting")
)

// StateConflict: the row is not at the version named. Current is nil when
// GitLoom did not say what is there.
type StateConflict struct{ Current *StateRemote }

func (*StateConflict) Error() string { return "work: the state row changed in GitLoom" }

// StateRefused: GitLoom will never accept this row as it is.
type StateRefused struct {
	Status int
	Code   string
}

func (e *StateRefused) Error() string {
	return fmt.Sprintf("work: GitLoom refused the row: %d %s", e.Status, e.Code)
}

type httpState struct {
	base, namespace, key string
	http                 *http.Client
}

// NewStateClient talks to /v1/state of the GitLoom at base, in namespace
// ("<root>-state").
func NewStateClient(base, namespace, apiKey string) StateClient {
	return &httpState{base: strings.TrimRight(base, "/"), namespace: namespace, key: apiKey, http: &http.Client{Timeout: 10 * time.Second}}
}

func (c *httpState) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	q.Set("namespace", c.namespace)
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path+"?"+q.Encode(), rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 == 2 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("work: GitLoom's answer: %w", err)
		}
		return nil
	}
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		Current *StateRemote `json:"current"`
	}
	_ = json.Unmarshal(raw, &e)
	switch code := e.Error.Code; res.StatusCode {
	case http.StatusNotFound:
		if code == "state_not_found" {
			return ErrStateMissing
		}
		return ErrStateOld
	case http.StatusConflict:
		if code == "boundary_mismatch" {
			return &StateRefused{Status: res.StatusCode, Code: code}
		}
		return &StateConflict{Current: e.Current}
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		switch code {
		case "invalid_namespace":
			return ErrStateConfig
		case "": // not GitLoom's answer: something between here and there
		default:
			return &StateRefused{Status: res.StatusCode, Code: code}
		}
	}
	return fmt.Errorf("work: GitLoom answered %d %s", res.StatusCode, e.Error.Code)
}

func orNull(ms int64) *time.Time {
	if ms == 0 {
		return nil
	}
	t := time.UnixMilli(ms).UTC()
	return &t
}

func (c *httpState) Put(ctx context.Context, key string, ifVersion int64, p StatePut) (int64, error) {
	var out struct {
		Version int64 `json:"version"`
	}
	err := c.do(ctx, http.MethodPut, "/v1/state/"+url.PathEscape(key), url.Values{"if_version": {strconv.FormatInt(ifVersion, 10)}},
		map[string]any{"boundary": p.Boundary, "value": p.Value, "expires_at": orNull(p.ExpiresAt), "purge_after": orNull(p.PurgeAfter)}, &out)
	if err == nil && out.Version == 0 {
		err = errors.New("work: GitLoom's answer has no version")
	}
	return out.Version, err
}

func (c *httpState) Get(ctx context.Context, key string) (out StateRemote, err error) {
	err = c.do(ctx, http.MethodGet, "/v1/state/"+url.PathEscape(key), url.Values{}, nil, &out)
	return
}

func (c *httpState) List(ctx context.Context, prefix, after string, limit int) ([]StateRemote, string, error) {
	var out struct {
		Items []StateRemote `json:"items"`
		Next  string        `json:"next"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/state", url.Values{"prefix": {prefix}, "after": {after}, "limit": {strconv.Itoa(limit)}}, nil, &out)
	return out.Items, out.Next, err
}
