package outbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// AssistantApprovals is KARMAX's door to its own approvals, with the token that opens nothing else.
type AssistantApprovals struct {
	URL    string
	Token  string
	Client *http.Client
}

// AssistantApproval is one of them, as KARMAX gives it.
type AssistantApproval struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Reason string `json:"reason"`
	Action string `json:"action"`
	Masked bool   `json:"masked"`
	Seen   string `json:"seen"`
	Floor  struct {
		State string `json:"state"`
		Rule  string `json:"rule"`
	} `json:"floor"`
	// Raised is "own" (by KARMAX itself, or in the operator's own chat), "chat" (another person's), or "": not known.
	Raised       string           `json:"raised"`
	At           time.Time        `json:"at"`
	State        string           `json:"state"`
	Note         string           `json:"note"`
	NeedsCode    bool             `json:"needs_code"`
	YesElsewhere string           `json:"yes_elsewhere"`
	Decided      time.Time        `json:"decided"`
	DecidedBy    *AssistantPerson `json:"decided_by"`
	// CodeOnly: this KARMAX knows the request for the code alone, AskCode.
	CodeOnly bool `json:"code_only"`
}

// AssistantPerson is who decided.
type AssistantPerson struct {
	Login string `json:"login"`
	Name  string `json:"name,omitempty"`
}

// AssistantDecision is a person's decision on one text of an approval.
type AssistantDecision struct {
	Approve bool            `json:"approve"`
	Seen    string          `json:"seen"`
	Reason  string          `json:"reason,omitempty"`
	Code    string          `json:"code,omitempty"`
	By      AssistantPerson `json:"by"`
}

// AssistantRefused is a decision that KARMAX did not take, and nothing was decided by it. Why is one of its words:
// changed, decided, code, elsewhere, or "".
type AssistantRefused struct {
	Status    int
	Why, Text string
	Now       *AssistantApproval // as it is now, when KARMAX said it
}

func (e *AssistantRefused) Error() string { return e.Text }

// List is the approvals that wait, and those decided in the last 7 days; more is how many wait that are older, which
// KARMAX left out.
func (k AssistantApprovals) List(ctx context.Context) (l []AssistantApproval, more int, err error) {
	var out struct {
		More      int                  `json:"more"`
		Approvals *[]AssistantApproval `json:"approvals"`
	}
	if err := k.do(ctx, http.MethodGet, "/api/fleet/approvals", nil, &out); err != nil {
		return nil, 0, err
	}
	if out.Approvals == nil {
		return nil, 0, errors.New("KARMAX gave no list of approvals")
	}
	return *out.Approvals, max(0, out.More), nil
}

// Decide passes a decision on. An *AssistantRefused decided nothing; after any other error nobody knows.
func (k AssistantApprovals) Decide(ctx context.Context, id string, in AssistantDecision) (AssistantApproval, error) {
	var out struct {
		Approval *AssistantApproval `json:"approval"`
	}
	if err := k.do(ctx, http.MethodPost, "/api/fleet/approvals/"+url.PathEscape(id)+"/decision", in, &out); err != nil {
		return AssistantApproval{}, err
	}
	if out.Approval == nil {
		return AssistantApproval{}, errors.New("KARMAX did not say what became of it")
	}
	return *out.Approval, nil
}

// What became of a request for the code alone.
const (
	AssistantCodeSent      = "sent"       // it is in the operator's chat, or on its way
	AssistantCodeNotNeeded = "not_needed" // a yes takes none now
)

// AskCode has the code for a yes to one text of an approval sent to the operator's chat. It decides nothing, and says no
// approve, so that a KARMAX that does not know it refuses it.
func (k AssistantApprovals) AskCode(ctx context.Context, id, seen string, by AssistantPerson) (code string, now AssistantApproval, err error) {
	in := struct {
		CodeOnly bool            `json:"code_only"`
		Seen     string          `json:"seen"`
		By       AssistantPerson `json:"by"`
	}{true, seen, by}
	var out struct {
		Code     string             `json:"code"`
		Approval *AssistantApproval `json:"approval"`
	}
	if err := k.do(ctx, http.MethodPost, "/api/fleet/approvals/"+url.PathEscape(id)+"/decision", in, &out); err != nil {
		return "", now, err
	}
	if out.Approval == nil || out.Code != AssistantCodeSent && out.Code != AssistantCodeNotNeeded {
		return "", now, errors.New("KARMAX did not say what became of the code")
	}
	return out.Code, *out.Approval, nil
}

func (k AssistantApprovals) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(k.URL, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+k.Token)
	c := k.Client
	if c == nil {
		c = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusOK {
		return json.Unmarshal(b, out)
	}
	var e struct {
		Error    string             `json:"error"`
		Reason   string             `json:"reason"`
		Approval *AssistantApproval `json:"approval"`
	}
	if json.Unmarshal(b, &e) != nil || e.Error == "" || resp.StatusCode == http.StatusInternalServerError {
		return fmt.Errorf("KARMAX: %s", resp.Status)
	}
	return &AssistantRefused{Status: resp.StatusCode, Why: e.Reason, Text: e.Error, Now: e.Approval}
}
