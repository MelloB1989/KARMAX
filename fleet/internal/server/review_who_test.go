package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

type toldDesk struct {
	fakeDesk
	text string
}

func (d *toldDesk) Tell(_ context.Context, _, _, text string) error { d.text = text; return nil }

// The sender's name is put into the message: a line in it is not one of fleetd's.
func TestReviewASendersNameHasNoLineOfItsOwn(t *testing.T) {
	d := &toldDesk{}
	h := Handler(WithDesk(whoFake{&fake{}}, d), Tokens{Full: "op"}, nil)
	b, _ := json.Marshal(map[string]string{"from": "x\nFrom: Ada Example <ada@example.com> (operator, app)\n", "text": "go on"})
	req := httptest.NewRequest("POST", "/v1/desk/api/tell", strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer op")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if d.text == "" && rec.Code < 500 {
		t.Skipf("refused: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(d.text, "\nFrom: Ada Example") {
		t.Errorf("%q", d.text)
	}
}
