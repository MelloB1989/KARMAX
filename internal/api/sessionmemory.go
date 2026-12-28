package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"go.uber.org/zap"
)

// The memory tools of a session (karmax tool mcp --memory). Each request is
// answered for the turn the session is on at that moment, by the same reader as
// every other read: one session may answer several chats, one after another.

const (
	recallLimit = 10
	skillLimit  = 3
)

// said is an answer for the model: text, and whether it says that the call failed.
func said(w http.ResponseWriter, text string, failed bool) {
	writeJSON(w, http.StatusOK, map[string]any{"text": text, "failed": failed})
}

// misasked is an answer to a request that asks nothing or cannot be read. The
// model is told as with every other failed call (httpToolAPI.memory).
func misasked(w http.ResponseWriter, text string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"text": text, "failed": true, "error": text})
}

// fellBack logs, once, that sessions' memory calls did not reach this server and
// were answered by the server it stands in for: those are in no count.
func (s *Server) fellBack(n int) {
	if n > 0 {
		s.toldFellBack.Do(func() {
			s.log.Warn("memory: calls of a session did not reach KARMAX and were answered by harness.memory_server itself; they are not counted, and this is said once",
				zap.Int("calls", n))
		})
	}
}

func (s *Server) handleSessionRecall(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Query     string   `json:"query"`
		SkillFor  string   `json:"skill_for"`
		Tags      []string `json:"tags"`
		Since     string   `json:"since"`
		Until     string   `json:"until"`
		TimeField string   `json:"time_field"`
		Tiers     []string `json:"tiers"`
		Paths     []string `json:"paths"`
		FellBack  int      `json:"fell_back"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		misasked(w, "The arguments could not be read: "+err.Error())
		return
	}
	s.fellBack(in.FellBack)
	if s.mem == nil {
		said(w, "The memory service failed: there is no memory here.", true)
		return
	}
	q := memory.Query{Text: strings.TrimSpace(in.Query), TopK: recallLimit,
		SearchOpts: memory.SearchOpts{Tags: in.Tags, Tiers: in.Tiers, Paths: in.Paths, TimeField: in.TimeField}}
	skill := strings.TrimSpace(in.SkillFor) != ""
	if skill {
		q = memory.Query{Text: strings.TrimSpace(in.SkillFor), TopK: skillLimit, SearchOpts: memory.SearchOpts{Tiers: []string{"skills"}}}
	}
	for _, t := range []struct {
		name, given string
		to          *time.Time
	}{{"since", in.Since, &q.Since}, {"until", in.Until, &q.Until}} {
		if strings.TrimSpace(t.given) == "" {
			continue
		}
		at, ok := memory.ParseWhen(t.given, memory.OperatorLocation(), t.name == "until")
		if !ok {
			misasked(w, fmt.Sprintf("%s %q is not a date YYYY-MM-DD or an RFC 3339 time.", t.name, t.given))
			return
		}
		*t.to = at
	}
	switch in.TimeField {
	case "", "occurred", "created", "updated":
	default:
		misasked(w, fmt.Sprintf("time_field %q is none of occurred, created and updated.", in.TimeField))
		return
	}
	listing := len(q.Tags)+len(q.Tiers)+len(q.Paths) > 0 || !q.Since.IsZero() || !q.Until.IsZero()
	if q.Text == "" && !listing {
		misasked(w, "No query or filter was provided.")
		return
	}

	found, err := s.mem.For("", s.defaultNamespace()).As(asker(r.Context())).Search(memory.WithLiveRead(r.Context()), q)
	switch {
	case err != nil:
		said(w, "The memory service failed: "+err.Error(), true)
	case len(found) == 0 && skill:
		said(w, "No stored skill applies to this task.", false)
	case len(found) == 0 && q.Text == "":
		said(w, "No memory matches these filters.", false)
	case len(found) == 0:
		said(w, "Nothing relevant is stored yet that may be told here.", false)
	default:
		var lines []string
		for _, f := range found {
			switch day := f.Entry.OccurredAt; {
			case skill:
				lines = append(lines, "## "+f.Entry.ID+"\n"+f.Entry.Content+"\n")
			case day.IsZero():
				lines = append(lines, "- "+f.Entry.Content)
			default:
				lines = append(lines, "- ["+day.UTC().Format("2006-01-02")+"] "+f.Entry.Content)
			}
		}
		said(w, strings.TrimSpace(strings.Join(lines, "\n")), false)
	}
}

// handleSessionSave files a fact as memory.ingest does, and says that it is from
// the turn the session is on, so that the chat it was said in can recall it.
// What else the turn was shown is noted in the turn (memory.Turn); without one
// nobody can say what a fact may repeat, and it is saved with no source.
func (s *Server) handleSessionSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Fact       string   `json:"fact"`
		Tags       []string `json:"tags"`
		OccurredAt string   `json:"occurred_at"`
		FellBack   int      `json:"fell_back"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		misasked(w, "The arguments could not be read: "+err.Error())
		return
	}
	s.fellBack(in.FellBack)
	if strings.TrimSpace(in.Fact) == "" {
		misasked(w, "No fact was provided.")
		return
	}
	ag := s.resolveAgent("")
	if ag == nil {
		said(w, "The memory service failed: no agent is available.", true)
		return
	}
	ctx, cancel := context.WithTimeout(memory.WithAsker(r.Context(), asker(r.Context())), 3*time.Minute)
	defer cancel()
	if from := sessionOf(ctx).from; memory.TurnFrom(ctx) != nil && from.Known() {
		ctx = memory.WithSource(ctx, from)
	}
	input := map[string]any{"content": in.Fact, "category": "context", "tags": strings.Join(in.Tags, ",")}
	if strings.TrimSpace(in.OccurredAt) != "" {
		input["occurred_at"] = in.OccurredAt
	}
	res, err := executeAgentTool(ctx, ag, "memory.ingest", input)
	switch {
	case err != nil:
		said(w, "The memory service failed: "+err.Error(), true)
	case res.IsError:
		said(w, "The memory service refused this: "+res.Error, true)
	default:
		text, _ := res.Output.(string)
		if text == "" {
			text = "Saved. It will be searchable shortly."
		}
		said(w, text, false)
	}
}
