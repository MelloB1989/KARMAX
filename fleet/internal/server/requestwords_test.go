package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestOwnWordsAnswerAQuestionWithChoices(t *testing.T) {
	t.Parallel()
	m := newRequestRig(t)
	r := m.ask(`{"to":"owner","kind":"question","title":"Which blue?","choices":[{"id":"navy","label":"Navy","suggested":true,"why":"the shop has it"},{"id":"sky","label":"Sky"}]}`)
	in := m.inbox(adaIP)
	if len(in.Items) != 1 || !in.Items[0].Words || !in.Items[0].Choices[0].Suggested || in.Items[0].Choices[0].Why != "the shop has it" || in.Items[0].Choices[1].Suggested {
		t.Fatalf("Ada's inbox: %+v", in)
	}
	m.step()
	m.chat.Lock()
	if n := len(m.chat.sent); n != 1 || !strings.Contains(m.chat.sent[0].Text, "Suggested: Navy (the shop has it)") {
		t.Errorf("her chat: %+v", m.chat.sent)
	}
	m.chat.Unlock()
	if x := m.request(r.Request); x.State != "open" || x.Answer.Choice != "" {
		t.Errorf("the suggestion was chosen by itself: %+v", x)
	}
	for body, code := range map[string]int{`{}`: 400, `{"choice":"green","text":"x"}`: 400} {
		if rec := m.do(adaIP, "POST", answerPath(r.Request), body); rec.Code != code {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := m.do(adaIP, "POST", answerPath(r.Request), `{"text":"Neither: take green."}`); rec.Code != 200 {
		t.Fatalf("own words: %d %s", rec.Code, rec.Body)
	}
	if x := m.request(r.Request); x.State != "answered" || x.Answer.Choice != "" || x.Answer.Words != "Neither: take green." {
		t.Errorf("kept %+v", x.Answer)
	}
	m.step()
	if s := fmt.Sprintf("%+v", m.told); !strings.Contains(s, "Neither: take green.") {
		t.Errorf("the asker is told %s", s)
	}
}

func TestAnApprovalTakesNoOwnWords(t *testing.T) {
	t.Parallel()
	m := newRequestRig(t)
	r := m.ask(approve)
	if in := m.inbox(adaIP); in.Items[0].Words {
		t.Error("it says that it takes own words")
	}
	if rec := m.do(adaIP, "POST", answerPath(r.Request), `{"text":"well, yes"}`); rec.Code != 400 {
		t.Errorf("words alone: %d %s", rec.Code, rec.Body)
	}
	if rec := m.do(adaIP, "POST", answerPath(r.Request), `{"choice":"reject","text":"not yet"}`); rec.Code != 200 {
		t.Errorf("with a reason: %d %s", rec.Code, rec.Body)
	}
}

func TestSuggestionsAreChecked(t *testing.T) {
	t.Parallel()
	m := newRequestRig(t)
	for choices, want := range map[string]string{
		`{"id":"a","suggested":true},{"id":"b","suggested":true}`: "only one",
		`{"id":"a","why":"x"}`: "why is for",
		`{"id":"a","suggested":true,"why":"` + strings.Repeat("é", 161) + `"}`: "at most 160",
	} {
		rec := m.api("POST", fleetapi.PathRequests, "lead-token-shop", `{"to":"owner","kind":"question","title":"Which?","choices":[`+choices+`]}`)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%.60s: %d %s", choices, rec.Code, rec.Body)
		}
	}
}
