package memory

// GitLoom's fact check (POST /v1/facts/check), and KARMAX_MEMORY_FACTCHECK's
// shadow: beside every compared save, the check is asked what it makes of the
// fact, and its verdict is counted against what the save did. Nothing is
// written and no answer changes. Only counts are logged: no text, no slug.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

const (
	// factCheckWait bounds one check: past it, the save is as today.
	factCheckWait = 2 * time.Second
	// factsAbsentFor is how long a GitLoom without /v1/facts/check is not
	// asked again.
	factsAbsentFor = 10 * time.Minute
	// factCheckBody is the largest check GitLoom takes (413 past it).
	factCheckBody = 64 << 10
	// factCandidates is the most candidates a check gives.
	factCandidates = 8
	// shadowChecks is how many checks may wait at once; more are skipped.
	shadowChecks = 4
	// gitloomDefaultURL is the SDK's default deployment.
	gitloomDefaultURL = "https://api.gitloom.cloud"
)

// Check verdicts, as GitLoom gives them.
const (
	CheckSame        = "same"
	CheckUpdate      = "update"
	CheckContradicts = "contradicts"
	CheckNew         = "new"
	CheckUndecided   = "undecided"
)

// errFactsAbsent is a GitLoom that has no fact check, or keeps no facts yet.
var errFactsAbsent = errors.New("memory: GitLoom has no fact check")

// FactCandidate is a record or section the check found near a proposal.
type FactCandidate struct {
	ID       string  `json:"id,omitempty"`
	Path     string  `json:"path"`
	Subject  string  `json:"subject,omitempty"`
	Kind     string  `json:"kind,omitempty"`
	Field    string  `json:"field,omitempty"`
	Current  bool    `json:"current"`
	Relation string  `json:"relation"`
	Why      string  `json:"why"`
	Score    float64 `json:"score,omitempty"`
	Text     string  `json:"text"`
}

// FactCheck is GitLoom's answer to a check.
type FactCheck struct {
	Verdict    string          `json:"verdict"`
	Of         string          `json:"of,omitempty"`
	Why        string          `json:"why"`
	Place      string          `json:"place"`
	ToSplit    string          `json:"to_split,omitempty"`
	Version    string          `json:"version"`
	Commit     string          `json:"commit"`
	Candidates []FactCandidate `json:"candidates"`
	Semantic   string          `json:"semantic"`
}

// checkRequest is GitLoom's engine.CheckRequest; it refuses unknown fields.
type checkRequest struct {
	Subject      string `json:"subject"`
	Kind         string `json:"kind"`
	Field        string `json:"field,omitempty"`
	Value        string `json:"value,omitempty"`
	Text         string `json:"text"`
	Valid        string `json:"valid,omitempty"`
	Said         string `json:"said,omitempty"`
	Source       string `json:"source,omitempty"`
	Aud          string `json:"aud,omitempty"`
	Boundary     string `json:"boundary,omitempty"`
	SourceAsGood bool   `json:"source_as_good,omitempty"`
}

// factChecker asks one namespace's GitLoom for checks.
type factChecker struct {
	base, key, namespace string
	http                 *http.Client
	now                  func() time.Time
	wait                 time.Duration // bounds one check

	mu          sync.Mutex
	absentUntil time.Time
}

func newFactChecker(cfg GitLoomConfig) *factChecker {
	return &factChecker{
		base:      strings.TrimSuffix(firstNonEmpty(cfg.BaseURL, gitloomDefaultURL), "/"),
		key:       cfg.APIKey,
		namespace: cfg.Namespace,
		http:      &http.Client{Timeout: factCheckWait},
		now:       time.Now,
		wait:      factCheckWait,
	}
}

// check asks what r is to the store. asGood is the client's word that r's
// source is as good as the one it would replace. A GitLoom without the check
// (404, or 409 facts_not_built while it keeps no facts) is errFactsAbsent, and is not asked
// again for factsAbsentFor.
func (c *factChecker) check(ctx context.Context, r FactRecord, asGood bool) (FactCheck, error) {
	c.mu.Lock()
	absent := c.now().Before(c.absentUntil)
	c.mu.Unlock()
	if absent {
		return FactCheck{}, errFactsAbsent
	}
	if !slices.Contains(factKinds, r.Kind) || r.Text == "" {
		return FactCheck{}, fmt.Errorf("memory: not a record GitLoom takes (kind %q)", r.Kind)
	}
	body, err := json.Marshal(checkRequest{Subject: r.Subject, Kind: r.Kind, Field: r.Field, Value: r.Value, Text: r.Text,
		Valid: r.Valid, Said: r.Said, Source: r.Src, Aud: r.Aud, Boundary: r.Boundary, SourceAsGood: asGood})
	if err != nil {
		return FactCheck{}, err
	}
	if len(body) > factCheckBody {
		return FactCheck{}, fmt.Errorf("memory: fact check: %d bytes, more than GitLoom takes", len(body))
	}
	ctx, cancel := context.WithTimeout(ctx, c.wait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.base+"/v1/facts/check?namespace="+url.QueryEscape(c.namespace), bytes.NewReader(body))
	if err != nil {
		return FactCheck{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return FactCheck{}, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return FactCheck{}, err
	}
	switch {
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusConflict && errorCode(raw) == "facts_not_built":
		c.mu.Lock()
		c.absentUntil = c.now().Add(factsAbsentFor)
		c.mu.Unlock()
		return FactCheck{}, errFactsAbsent
	case res.StatusCode != http.StatusOK:
		return FactCheck{}, fmt.Errorf("memory: fact check: HTTP %d %s", res.StatusCode, errorCode(raw))
	}
	var out FactCheck
	if err := json.Unmarshal(raw, &out); err != nil {
		return FactCheck{}, fmt.Errorf("memory: fact check: %w", err)
	}
	if !slices.Contains([]string{CheckSame, CheckUpdate, CheckContradicts, CheckNew, CheckUndecided}, out.Verdict) {
		return FactCheck{}, fmt.Errorf("memory: fact check: verdict %q is not one this client knows", clip(out.Verdict, 40))
	}
	out.Candidates = out.Candidates[:min(len(out.Candidates), factCandidates)]
	return out, nil
}

// errorCode is the code of GitLoom's error body, or "" when there is none.
func errorCode(raw []byte) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return ""
	}
	return clip(e.Error.Code, 40)
}

// factShadow asks the check beside saves and counts how it agrees.
type factShadow struct {
	checker *factChecker
	log     *zap.Logger
	slots   chan struct{}

	mu     sync.Mutex
	day    string
	counts map[string]int64
	topics map[string]bool // the topic subjects of the day, by hash
}

func newFactShadow(cfg GitLoomConfig, log *zap.Logger) *factShadow {
	return &factShadow{checker: newFactChecker(cfg), log: log, slots: make(chan struct{}, shadowChecks),
		counts: map[string]int64{}, topics: map[string]bool{}}
}

// shadowStart asks the check about entry before it is saved, so that the save
// cannot answer it. The returned func is given what the save did; it is nil
// when the shadow is off or entry is not a fact. The register is asked
// beside the save too, and a name it does not know is counted only once the
// save is over.
func (m *Manager) shadowStart(entry MemoryEntry) func(Saved, error) {
	m.mu.Lock()
	sh, reg, folders := m.factShadow, m.subjects, m.people != nil
	m.mu.Unlock()
	if sh == nil || entry.Category == CategoryLog || entry.Category == CategoryHowto {
		return nil
	}
	select {
	case sh.slots <- struct{}{}:
	default:
		sh.count(time.Now(), "skipped=busy")
		return nil
	}
	entry.Tags = slices.Clone(entry.Tags) // the save goes on with its own
	saved := make(chan Saved, 1)
	go func() {
		defer func() { <-sh.slots }()
		r := recordOf(entry, reg)
		got, err := sh.checker.check(context.Background(), r, entry.Source.Operator)
		s, ok := <-saved
		sh.observe(time.Now(), r, s, ok, got, err)
		if r.Unresolved == "" {
			return
		}
		typ := firstNonEmpty(preferredType(entry), SubjectTopic)
		if typ == SubjectPerson && folders && foldersCount(entry, r.Unresolved) {
			return // counted when its folder was looked for
		}
		reg.Unresolved(typ, r.Unresolved, PathFor(entry, nil), time.Now())
	}()
	return func(s Saved, err error) {
		if err != nil {
			close(saved)
			return
		}
		saved <- s
	}
}

// foldersCount reports whether people's folders count a name of an entry that
// is nobody's (peopleDirs.place): only of a note about a person, and only the
// name its tags give.
func foldersCount(e MemoryEntry, name string) bool {
	return aboutPeople[strings.ToLower(strings.TrimSpace(e.Category))] && store.AliasKey(subjectTag(e)) == store.AliasKey(name)
}

// observe counts one check against one save. saved is false when the save
// failed.
func (sh *factShadow) observe(now time.Time, r FactRecord, s Saved, saved bool, got FactCheck, err error) {
	today := todayOf(s, saved)
	keys := []string{"kind=" + r.Kind}
	if r.Field != "" {
		keys = append(keys, "field")
	}
	switch {
	case r.Known:
		keys = append(keys, "subject=known", "known="+r.Type)
	default:
		keys = append(keys, "subject=topic")
	}
	if r.Unresolved != "" {
		keys = append(keys, "unresolved")
	}
	switch {
	case errors.Is(err, errFactsAbsent):
		keys = append(keys, "check=absent")
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		keys = append(keys, "check=timeout")
	case err != nil:
		keys = append(keys, "check=error")
	default:
		keys = append(keys, "pair="+today+"/"+got.Verdict)
		// The only way the check could lose something: it would drop a fact
		// as said already that today's save kept as its own.
		if got.Verdict == CheckSame && (today == "new" || today == "linked") {
			keys = append(keys, "lost_if_on")
		}
	}
	sh.mu.Lock()
	sh.roll(now)
	if !r.Known {
		sh.topics[shortHash(r.Subject)] = true
	}
	for _, k := range keys {
		sh.counts[k]++
	}
	sh.mu.Unlock()
	if err == nil {
		sh.log.Debug("memory: factcheck (shadow)", zap.String("today", today), zap.String("check", got.Verdict),
			zap.String("kind", r.Kind), zap.Bool("known", r.Known), zap.Int("candidates", len(got.Candidates)))
	}
}

// count adds one to a count.
func (sh *factShadow) count(now time.Time, key string) {
	sh.mu.Lock()
	sh.roll(now)
	sh.counts[key]++
	sh.mu.Unlock()
}

// roll logs the day's counts once the day is over and starts the next. mu is
// held.
func (sh *factShadow) roll(now time.Time) {
	d := now.Format(time.DateOnly)
	if sh.day == d {
		return
	}
	if sh.day != "" {
		sh.log.Info("memory: factcheck (shadow) day", sh.summary()...)
	}
	sh.day, sh.counts, sh.topics = d, map[string]int64{}, map[string]bool{}
}

// summary is the day's counts as log fields, in a fixed order. mu is held.
func (sh *factShadow) summary() []zap.Field {
	keys := make([]string, 0, len(sh.counts))
	for k := range sh.counts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := []zap.Field{zap.String("day", sh.day), zap.Int("topics", len(sh.topics))}
	for _, k := range keys {
		out = append(out, zap.Int64(k, sh.counts[k]))
	}
	return out
}

// todayOf is what today's save did, in the words the counts use.
func todayOf(s Saved, saved bool) string {
	switch {
	case !saved:
		return "failed"
	case s.State == SaveSame:
		return "same"
	case s.State == SaveReplaced:
		return "replaced"
	case s.State == SaveOver:
		return "over"
	case s.State == SaveDropped:
		return "dropped"
	case s.Of != "":
		return "linked"
	}
	return "new"
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}
