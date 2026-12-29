package hosts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// TailnetFleet sets c to the fleetd of the tailnet this machine is on; with
// no Tailscale up, the last one used, else the one connect saved.
func (c *Conn) TailnetFleet() error {
	if b, err := Open(""); err != nil {
		return err
	} else if f, err := b.read(); err == nil && f.byID(f.Chosen) != nil {
		n, err := b.Conn(f.Chosen)
		if err != nil {
			return err
		}
		if why := b.lost(f.byID(f.Chosen)); why != "" {
			NoteToken(why)
		}
		n.Timeout, n.Agent = c.Timeout, c.Agent
		*c = *n
		return nil
	}
	st, err := CurrentTailnet(true)
	if err != nil {
		if f, ok := LastFleet(); ok {
			c.use(f)
			return nil
		}
		c.Base = SavedServer()
		if c.Base == "" {
			return fmt.Errorf("no fleetd to talk to: run fleetctl connect http://<fleetd host>:7878 (it is on your tailnet), or set FLEETD_URL")
		}
		if f, ok := FleetWithURL(c.Base); ok {
			c.Tailnet, c.Host, c.id = f.Tailnet, f.Host, f.ID
		} else {
			c.bare = true
		}
		return nil
	}
	f, err := FleetFor(st, os.Stderr, true)
	if err != nil {
		return err
	}
	if why := Lost(st, f); why != "" {
		NoteToken(why)
	}
	_ = MigrateSingleFiles()
	SaveLast(f.Tailnet)
	c.use(f)
	return nil
}

// use points c at f. What a Book bound to another host, its token first, does
// not come along.
func (c *Conn) use(f Fleet) {
	if c.book != nil {
		*c = Conn{Agent: c.Agent, Timeout: c.Timeout, Looked: c.Looked}
	}
	c.Base, c.Tailnet, c.Host, c.Reached, c.id = f.URL, f.Tailnet, f.Host, f.Reached, f.ID
	c.bare, c.Fleetd = false, false
}

// moved: the tailnet's saved fleetd did not answer at all, so look for it
// again, once; true when another one was found and c now points at it.
func (c *Conn) moved(err error) bool {
	var op *net.OpError
	if c.Tailnet == "" || c.Looked || !errors.As(err, &op) || op.Op != "dial" {
		return false
	}
	c.Looked = true
	st, serr := CurrentTailnet(true)
	if serr != nil || st.Tailnet != c.Tailnet {
		return false
	}
	was := Fleet{URL: c.Base}
	for _, o := range AllFleets() {
		if o.Tailnet == c.Tailnet && o.URL == c.Base {
			was.Device = o.Device
		}
	}
	f, derr := DiscoverFleet(st, os.Stderr, was, true)
	if derr != nil {
		return false
	}
	c.use(f)
	return true
}

// reachedNow records that the tailnet's fleetd answered, at most once a minute.
func (c *Conn) reachedNow() {
	if c.Tailnet == "" && c.id == "" || justNow(c.Reached, time.Now()) {
		return
	}
	c.Reached = time.Now()
	if c.id != "" {
		if b, err := Open(""); err == nil {
			b.touch(c.id, c.Reached)
		}
		return
	}
	TouchFleet(c.Tailnet, c.Reached)
}

// LinkConn is a way to an address that a link or a file named. It carries no
// token or key of this machine's.
func LinkConn(base string) *Conn { return &Conn{Base: base, bare: true} }

// Open sends a request that streams: no overall timeout (a transfer takes as
// long as it takes), and the body is sent as it is read. A failing status is
// a *StatusError, like Do.
func (c *Conn) Open(ctx context.Context, method, path string, body io.Reader, hdr map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	tr := &http.Transport{Proxy: proxyFor, DialContext: dialTo(&net.Dialer{Timeout: 10 * time.Second}),
		ExpectContinueTimeout: 3 * time.Second, DisableKeepAlives: true}
	resp, err := (&http.Client{Transport: c.carry(c.over(tr))}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("fleetd unreachable at %s: %w", c.Base, err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return nil, &StatusError{Code: resp.StatusCode, Msg: e.Error, Body: b}
		}
		return nil, &StatusError{Code: resp.StatusCode, Msg: "fleetd: " + resp.Status, Body: b}
	}
	return resp, nil
}

// Conn is one way to one fleetd: FLEETD_URL and FLEET_TOKEN (or FLEET_TOKEN_FILE) from the environment, else
// fleet.yaml's listen address and the env file's token, else (no fleet.yaml:
// not a fleet host) the fleetd saved for the current tailnet, with no token.
type Conn struct {
	Base, Token string
	Timeout     time.Duration // 0: six minutes
	// Agent, in an agent's container, proves which agent calls (identity).
	Agent string
	// Tailnet is the one Base was saved for; Reached when it last answered,
	// and Looked once discovery ran again because it did not.
	Tailnet, Host string
	Reached       time.Time
	Looked        bool
	// here, when set, is the carrier's: it checks before each request that this
	// is the host that Base was saved for.
	here func(ctx context.Context, token bool) (place, error)
	id   string // its host in the book; "" when it is not known to be one
	// bare: Base came from a link, or was saved for no known tailnet. No token
	// or key of this machine's goes there.
	bare bool
	// Fleetd: Base is where this machine's fleet.yaml has fleetd listen.
	Fleetd bool
	// What a Book sets: the connections to use, itself, and whether the host
	// is another machine though its address is a loopback one.
	way    http.RoundTripper
	book   *Book
	remote bool
}

func (c *Conn) Do(method, path string, in, out any) error {
	err := c.send(method, path, in, out)
	if c.moved(err) {
		err = c.send(method, path, in, out)
	}
	if err == nil {
		c.reachedNow()
	}
	return err
}

func (c *Conn) send(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.Base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 6 * time.Minute
	}
	// A connect fleetd does not answer (its host is down) fails in seconds,
	// not the minutes TCP would wait: callers retry, or queue (tell).
	// One request, one connection: kept, each would stay open for good, for no other call has this transport.
	tr := &http.Transport{Proxy: proxyFor, DialContext: dialTo(&net.Dialer{Timeout: 10 * time.Second}), DisableKeepAlives: true}
	resp, err := (&http.Client{Timeout: timeout, Transport: c.carry(c.over(tr))}).Do(req)
	if err != nil {
		return fmt.Errorf("fleetd unreachable at %s: %w", c.Base, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return &StatusError{Code: resp.StatusCode, Msg: e.Error, Body: b}
		}
		return &StatusError{Code: resp.StatusCode, Msg: "fleetd: " + resp.Status, Body: b}
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// StatusError is fleetd answering with an error status.
type StatusError struct {
	Code int
	Msg  string
	Body []byte // the response, for callers that read more than the message
}

func (e *StatusError) Error() string { return e.Msg }

// Status is the HTTP status fleetd answered (the TUI's Files tab tells a
// refusal from a link that broke by it).
func (e *StatusError) Status() int { return e.Code }

// FleetOperatorToken is the operator's token for c's fleet, never another's:
// "" when this machine holds none, or tailscaled does not say it is on the
// token's tailnet now. An error means c's address may be another fleet's.
func (c *Conn) FleetOperatorToken() (string, error) {
	env, set := os.LookupEnv(OperatorTokenEnv)
	if env = strings.TrimSpace(env); set && env == "" {
		return "", nil
	}
	names := strings.TrimSpace(os.Getenv(OperatorTokenTailnetEnv))
	if c.bare {
		if env != "" {
			NoteToken(fmt.Sprintf("%s is not sent to %s: no saved host of a tailnet is there", OperatorTokenEnv, c.Base))
		}
		return "", nil
	}
	if c.Tailnet == "" && (names == "" || env == "") { // FLEETD_URL's, a fleet host's, or a saved server on no known tailnet
		yaml, _ := HasFleetYAML()
		given := os.Getenv("FLEETD_URL") != ""
		switch {
		case env != "" && (given || yaml):
			return env, nil
		case env != "":
			NoteToken(OperatorTokenEnv + " is not sent: Tailscale does not say which tailnet this is")
		case yaml && (!given || URLIsHere(c.Base, tailnet.Peer{}, false)):
			return ReadOperatorToken(OperatorTokenFile())
		}
		return "", nil
	}

	st, err := CurrentTailnet(false)
	if err == nil && c.Tailnet != "" && st.Tailnet != c.Tailnet {
		return "", fmt.Errorf("Tailscale is on tailnet %s now, not %s: nothing was sent", st.Tailnet, c.Tailnet)
	}
	tok := ""
	if c.Tailnet != "" {
		b, perr := Open("")
		if perr != nil {
			return "", perr
		}
		f, perr := b.read()
		if perr != nil {
			return "", perr
		}
		if h := f.at(c.Tailnet, c.Base); h != nil { // the host at c's address, not its tailnet's other ones
			if tok, perr = b.token(h); perr != nil {
				return "", perr
			}
		}
		if n := f.on(c.Tailnet); env != "" && strings.EqualFold(names, c.Tailnet) && n > 1 {
			NoteToken(fmt.Sprintf("%s is not sent: %d hosts are saved on tailnet %s, and it does not say which it is for. If one of them is a machine you no longer use, %s hosts rm <host> forgets it", OperatorTokenEnv, n, c.Tailnet, Program))
			env = ""
		}
	}
	if err != nil {
		if tok != "" || env != "" {
			NoteToken(fmt.Sprintf("the operator's token is not sent: Tailscale does not say which tailnet this is (%v)", err))
		}
		return "", nil
	}
	switch {
	case env == "":
	case names == "":
		NoteToken(fmt.Sprintf("%s is not sent: it does not say which fleet it is for; set %s=<its tailnet> (this one is %s)", OperatorTokenEnv, OperatorTokenTailnetEnv, st.Tailnet))
	case !strings.EqualFold(names, st.Tailnet):
		NoteToken(fmt.Sprintf("%s is not sent: it is for tailnet %s, and this is %s", OperatorTokenEnv, names, st.Tailnet))
	default:
		return env, nil
	}
	return tok, nil
}

// AsOperator is c with the operator's token, when this machine holds it, for
// the calls that decide approvals; c itself otherwise.
func (c *Conn) AsOperator() (*Conn, error) {
	if c.book != nil && c.Token != "" {
		return c, nil // its host's own
	}
	t, err := c.FleetOperatorToken()
	if err != nil || t == "" {
		return c, err
	}
	o := *c
	o.Token = t
	return &o, nil
}

// TermDialError is what fleetd said when it refused the upgrade.
func TermDialError(base string, resp *http.Response, err error) error {
	if resp == nil {
		return fmt.Errorf("fleetd unreachable at %s: %w", base, err)
	}
	var b []byte
	if resp.Body != nil {
		b, _ = io.ReadAll(io.LimitReader(resp.Body, 4096))
	}
	var e struct{ Error string }
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		return &StatusError{Code: resp.StatusCode, Msg: e.Error, Body: b}
	}
	return &StatusError{Code: resp.StatusCode, Msg: "fleetd: " + resp.Status, Body: b}
}
