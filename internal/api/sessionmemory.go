package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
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

// sayTo writes an answer for the model: text, and whether it says that the call failed.
func sayTo(w http.ResponseWriter, text string, failed bool) {
	writeJSON(w, http.StatusOK, map[string]any{"text": text, "failed": failed})
}

// misasked is an answer to a request that asks nothing or cannot be read. The
// model is told as with every other failed call (httpToolAPI.memory).
func misasked(w http.ResponseWriter, text string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"text": text, "failed": true, "error": text})
}

// fellBack logs, once, that sessions' memory calls did not reach this server and
// were answered by the server it stands in for: those are in no count.
func (s *Server) fellBack(ctx context.Context, n int) {
	if n > 0 {
		// What that server told the session is known to nobody.
		memory.Saw(ctx, memory.Source{})
		s.toldFellBack.Do(func() {
			s.log.Warn("memory: calls of a session did not reach KARMAX and were answered by harness.memory_server itself; they are not counted, and this is said once",
				zap.Int("calls", n))
		})
	}
}

func (s *Server) handleSessionRecall(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Query     string `json:"query"`
		SkillFor  string `json:"skill_for"`
		Tags      words  `json:"tags"`
		Since     string `json:"since"`
		Until     string `json:"until"`
		TimeField string `json:"time_field"`
		Tiers     words  `json:"tiers"`
		Paths     words  `json:"paths"`
		FellBack  int    `json:"fell_back"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		misasked(w, "The arguments could not be read: "+err.Error())
		return
	}
	s.fellBack(r.Context(), in.FellBack)
	if s.mem == nil {
		sayTo(w, "The memory service failed: there is no memory here.", true)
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

	found, err := s.mem.For("", s.defaultNamespace()).As(asker(r.Context())).Search(memory.InPlaceOfRaw(memory.WithLiveRead(r.Context())), q)
	switch {
	case turnOver(r.Context()):
		sayTo(w, turnOverText, true)
	case err != nil:
		s.failed(w, "a session's recall", err.Error())
	case len(found) == 0 && skill:
		sayTo(w, "No stored skill applies to this task.", false)
	case len(found) == 0 && q.Text == "":
		sayTo(w, "No memory matches these filters.", false)
	case len(found) == 0:
		sayTo(w, "Nothing relevant is stored yet that may be told here.", false)
	default:
		var lines []string
		for _, f := range found {
			day := f.Entry.OccurredAt
			if day.IsZero() { // it is then of the day it was written
				day = f.Entry.CreatedAt
			}
			switch {
			case skill:
				// A document's name may come from a part of it that is held back.
				if name := f.Entry.ID; s.mem.Scopes() == memory.ScopesCount || asker(r.Context()).Operator {
					lines = append(lines, "## "+name)
				}
				lines = append(lines, f.Entry.Content+"\n")
			case day.IsZero():
				lines = append(lines, "- "+f.Entry.Content)
			default:
				lines = append(lines, "- ["+day.UTC().Format("2006-01-02")+"] "+f.Entry.Content)
			}
		}
		sayTo(w, strings.TrimSpace(strings.Join(lines, "\n")), false)
	}
}

const oneShotSaves = "Not saved: a session started for one task saves to memory only when the task is the operator's."

const savedText = "Saved. It will be searchable shortly."

// saveAsSaid keeps a fact while the rule only counts: as the server that
// KARMAX's stands in for keeps it, and with where it came from beside it.
func (s *Server) saveAsSaid(w http.ResponseWriter, ctx context.Context, fact string, tags []string, occurred string) {
	from := memory.SourceFrom(ctx).AfterTurn(ctx)
	at := from.At
	if strings.TrimSpace(occurred) != "" {
		var ok bool
		if at, ok = memory.ParseWhen(occurred, memory.OperatorLocation(), false); !ok {
			misasked(w, fmt.Sprintf("occurred_at %q is not a date YYYY-MM-DD or an RFC 3339 time.", occurred))
			return
		}
	}
	_, err := s.mem.For("", s.defaultNamespace()).SaveAsSaid(ctx, memory.MemoryEntry{Role: "system", Content: strings.TrimSpace(fact), Tags: tags,
		Category: "context", Importance: 2, OccurredAt: at, Source: from})
	if err != nil {
		s.failed(w, "a session's save", err.Error())
		return
	}
	sayTo(w, savedText, false)
}

// diskPath is an absolute path, or the address of the store, in an error.
var diskPath = regexp.MustCompile(`(^|[^\w.])(/[\w.~]|~/)|[A-Za-z]:\\`)

// failed tells the model that memory failed. An error that names a place on the
// disk is only logged: the path names the operator's home directory.
func (s *Server) failed(w http.ResponseWriter, what, why string) {
	s.log.Warn("memory: "+what+" failed", zap.String("error", why))
	if diskPath.MatchString(why) {
		why = "KARMAX's log says why"
	}
	sayTo(w, circle.ServiceFailed+": "+why, true)
}

// words are the entries of a list of a tool's arguments. Anything but a list is
// left out, as GitLoom's own server does, and so is an entry that is no word.
type words []string

func (l *words) UnmarshalJSON(b []byte) error {
	var all []any
	if json.Unmarshal(b, &all) != nil {
		return nil
	}
	for _, v := range all {
		if w, ok := v.(string); ok {
			*l = append(*l, w)
		}
	}
	return nil
}

// handleSessionSave files a fact as memory.ingest does, and says that it is from
// the turn the session is on, so that the chat it was said in can recall it.
// What else the turn was shown is noted in the turn (memory.Turn); without one
// nobody can say what a fact may repeat, and it is saved with no source.
func (s *Server) handleSessionSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Fact       string `json:"fact"`
		Tags       words  `json:"tags"`
		OccurredAt string `json:"occurred_at"`
		FellBack   int    `json:"fell_back"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		misasked(w, "The arguments could not be read: "+err.Error())
		return
	}
	s.fellBack(r.Context(), in.FellBack)
	if strings.TrimSpace(in.Fact) == "" {
		misasked(w, "No fact was provided.")
		return
	}
	if scopeFromContext(r.Context()) == scopeBrowserOnly && !asker(r.Context()).Operator {
		// With a text, so that no other server saves it instead.
		writeJSON(w, http.StatusForbidden, map[string]any{"text": oneShotSaves, "failed": true, "error": oneShotSaves})
		return
	}
	ag := s.resolveAgent("")
	if ag == nil {
		sayTo(w, "The memory service failed: no agent is available.", true)
		return
	}
	if turnOver(r.Context()) {
		sayTo(w, turnOverText, true)
		return
	}
	ctx, cancel := context.WithTimeout(memory.WithAsker(r.Context(), asker(r.Context())), 3*time.Minute)
	defer cancel()
	ctx = writingFor(ctx)
	if s.mem != nil && s.mem.Scopes() == memory.ScopesCount && !s.strictSessions {
		s.saveAsSaid(w, ctx, in.Fact, in.Tags, in.OccurredAt)
		return
	}
	input := map[string]any{"content": in.Fact, "category": "context", "tags": strings.Join(in.Tags, ",")}
	if strings.TrimSpace(in.OccurredAt) != "" {
		input["occurred_at"] = in.OccurredAt
	}
	res, err := executeAgentTool(ctx, ag, "memory.ingest", input)
	switch {
	case err != nil:
		s.failed(w, "a session's save", err.Error())
	case res.IsError && diskPath.MatchString(res.Error):
		s.failed(w, "a session's save", res.Error)
	case res.IsError:
		sayTo(w, "The memory service refused this: "+res.Error, true)
	default:
		text, _ := res.Output.(string)
		if text == "" {
			text = savedText
		}
		sayTo(w, text, false)
	}
}

// writingFor is ctx for what a session's token writes to memory: it is from the
// turn the session is on. A chat's is so only when what the turn was shown is
// known; without that, or between turns, it stays for the operator alone.
func writingFor(ctx context.Context) context.Context {
	from := sessionOf(ctx).from
	if !from.Known() || !from.Operator && memory.TurnFrom(ctx) == nil {
		return ctx
	}
	if from.Operator && from.Audience == "" { // a token says who asks, not for whom a fact is
		from.Audience = memory.AudienceOperator
	}
	return memory.WithSource(ctx, from)
}
