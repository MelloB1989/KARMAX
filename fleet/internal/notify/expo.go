package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// expoURL is Expo's push service. No setting changes it: what is pushed goes there or nowhere.
const expoURL = "https://exp.host/--/api/v2/push"

// expoBatch is how many messages Expo takes at a time.
const expoBatch = 100

// Expo sends through Expo's push service.
type Expo struct {
	Token string // the account's access token, "" for none
	// URL and Client are a test's own.
	URL    string
	Client *http.Client
}

// Message is one push to one device.
type Message struct {
	To    string         `json:"to"`
	Title string         `json:"title"`
	Body  string         `json:"body,omitempty"`
	Data  map[string]any `json:"data,omitempty"`
	Sound string         `json:"sound,omitempty"`
}

// Ticket is what became of a message: taken (ID), its device Gone, or neither, when Why says why.
type Ticket struct {
	ID    string
	Gone  bool
	Again bool // it may be taken later
	Why   string
}

// Status is an answer of the push service that is no 200.
type Status int

func (s Status) Error() string { return fmt.Sprintf("the push service answered %d", int(s)) }

type expoStatus struct {
	Status  string `json:"status"`
	ID      string `json:"id"`
	Message string `json:"message"`
	Details struct {
		Error string `json:"error"`
	} `json:"details"`
}

const (
	expoGone = "DeviceNotRegistered"
	expoBusy = "MessageRateExceeded" // too many to this device just now
)

// Send sends the messages and returns a ticket for each, by its place. With an error, those without a ticket may be sent again.
func (e Expo) Send(ctx context.Context, msgs []Message) ([]Ticket, error) {
	out := make([]Ticket, 0, len(msgs))
	for len(msgs) > 0 {
		batch := msgs[:min(expoBatch, len(msgs))]
		var in struct {
			Data []expoStatus `json:"data"`
		}
		err := e.post(ctx, "/send", batch, &in)
		if err == Status(http.StatusGone) && len(batch) == 1 {
			err, in.Data = nil, []expoStatus{{Status: "error"}}
			in.Data[0].Details.Error = expoGone
		}
		if err != nil {
			return out, err
		}
		if len(in.Data) != len(batch) {
			return out, fmt.Errorf("the push service answered %d tickets for %d messages", len(in.Data), len(batch))
		}
		for _, t := range in.Data {
			switch {
			case t.Status == "ok":
				out = append(out, Ticket{ID: t.ID})
			case t.Details.Error == expoGone:
				out = append(out, Ticket{Gone: true, Why: "the device is not registered any more"})
			default:
				out = append(out, Ticket{Again: t.Details.Error == expoBusy, Why: clip(t.Details.Error+" "+t.Message, 200)})
			}
		}
		msgs = msgs[len(batch):]
	}
	return out, nil
}

// Receipts asks what became of tickets: whether it is known, and whether the device is gone.
func (e Expo) Receipts(ctx context.Context, ids []string) (known, gone map[string]bool, why []string, err error) {
	var in struct {
		Data map[string]expoStatus `json:"data"`
	}
	if err := e.post(ctx, "/getReceipts", map[string]any{"ids": ids}, &in); err != nil {
		return nil, nil, nil, err
	}
	known, gone = map[string]bool{}, map[string]bool{}
	for id, r := range in.Data {
		known[id] = true
		if r.Details.Error == expoGone {
			gone[id] = true
		} else if r.Status != "ok" {
			why = append(why, clip(r.Details.Error+" "+r.Message, 200))
		}
	}
	return known, gone, why, nil
}

func (e Expo) post(ctx context.Context, path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	url := e.URL
	if url == "" {
		url = expoURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if e.Token != "" {
		req.Header.Set("Authorization", "Bearer "+e.Token)
	}
	c := e.Client
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return Status(resp.StatusCode)
	}
	return json.Unmarshal(body, out)
}
