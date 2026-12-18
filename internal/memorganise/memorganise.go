// Package memorganise keeps GitLoom memory in its taxonomy.
//
// Every memory has one canonical place (the folders memory.PathFor files into):
//
//	facts/people/<person>.md          one file per person (full-name slug)
//	facts/projects/<project>.md       one file per repo, product or project
//	facts/org/<topic>.md              the organisation's structure: teams, spaces, roles
//	facts/decisions/<topic>.md        decisions, who made them and when
//	facts/operator/<topic>.md         the operator themselves: accounts, machine, tools, setup
//	                                  (memory.SelfTopic: GITLOOM_SELF_TOPIC may rename it)
//	facts/reference/<topic>.md        where things live: links, docs, ids
//	facts/feedback/<topic>.md         feedback on how the assistant works
//	facts/context/<loop>/<yyyy-mm>.md a loop's own log
//	rules/<topic>.md                  standing rules, set by the operator or trusted people
//	incidents/meetings/<yyyy-mm-dd>-<slug>.md   one file per meeting
//	incidents/<yyyy>/<mm>/<slug>.md   short-lived, dated things
//	skills/...                        procedures
//
// The writers do not all keep to it: GitLoom's own extractor (save_memory)
// invents topics and hash-suffixed names, and a person can be filed under
// two spellings. The organiser, once a day, finds every file off the
// taxonomy and every likely duplicate, asks a Claude Code session where each
// belongs, checks the answer against the taxonomy, and moves the files with
// GitLoom's move-and-merge (the file arrives as a dated section of the
// canonical one, its tags, cues, links and history kept). It never forgets
// anything.
package memorganise

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

const slug = `[a-z0-9]+(?:-[a-z0-9]+)*`

var (
	canonical = []*regexp.Regexp{
		regexp.MustCompile(`^facts/context/` + slug + `/\d{4}-\d{2}(-part-\d+)?\.md$`),
		regexp.MustCompile(`^rules/` + slug + `\.md$`),
		regexp.MustCompile(`^incidents/meetings/\d{4}-\d{2}-\d{2}-` + slug + `\.md$`),
		regexp.MustCompile(`^incidents/\d{4}/\d{2}/` + slug + `\.md$`),
		regexp.MustCompile(`^skills/.+\.md$`),
	}
	// hashed is the content hash GitLoom's extractor appends to keep two
	// same-titled facts apart; here a subject has one file, so it is misfiled.
	hashed = regexp.MustCompile(`-[0-9a-f]{8}\.md$`)
	// factsFile is a subject's file one folder under facts/.
	factsFile = regexp.MustCompile(`^facts/(` + slug + `)/` + slug + `\.md$`)
	// factsDirs are the folders under facts/ that hold one file per subject,
	// besides the operator's own (memory.SelfTopic).
	factsDirs = map[string]bool{"people": true, "projects": true, "org": true, "decisions": true,
		"reference": true, "feedback": true}
)

// selfDir is the operator's own folder under facts/ ("operator").
func selfDir() string { return strings.TrimPrefix(memory.SelfTopic(), "facts/") }

// Canonical reports whether path (or a section of it) is where the taxonomy
// puts a memory.
func Canonical(path string) bool {
	path, _, _ = strings.Cut(path, "#")
	if hashed.MatchString(path) {
		return false
	}
	if m := factsFile.FindStringSubmatch(path); m != nil && (factsDirs[m[1]] || m[1] == selfDir()) {
		return true
	}
	for _, r := range canonical {
		if r.MatchString(path) {
			return true
		}
	}
	return false
}

// Topic is the taxonomy bucket a path counts under in the stats.
func Topic(path string) string {
	parts := strings.Split(path, "/")
	switch {
	case parts[0] == "incidents" && len(parts) > 1 && parts[1] == "meetings":
		return "incidents/meetings"
	case parts[0] == "incidents":
		return "incidents/dated"
	case parts[0] == "rules" || parts[0] == "skills":
		return parts[0]
	case len(parts) > 3 && parts[1] == "context":
		return "facts/context/<loop-log>"
	case len(parts) > 2:
		return strings.Join(parts[:2], "/")
	}
	return parts[0]
}

// Client is the part of GitLoom's API the organiser uses.
type Client struct {
	Base, Key, Namespace string
	// Author is the email the organiser's moves are committed as
	// (default memory-organise@localhost).
	Author string
	HTTP   *http.Client
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	if q == nil {
		q = url.Values{}
	}
	q.Set("namespace", c.Namespace)
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.Base, "/")+path+"?"+q.Encode(), rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("gitloom %s %s: %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw[:min(len(raw), 300)])))
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

type treeNode struct {
	Path     string     `json:"path"`
	Kind     string     `json:"kind"`
	Children []treeNode `json:"children"`
}

// Files lists every memory file.
func (c *Client) Files(ctx context.Context) ([]string, error) {
	var out struct {
		Tree treeNode `json:"tree"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/tree", url.Values{"depth": {"12"}}, nil, &out); err != nil {
		return nil, err
	}
	var acc []string
	var walk func(n treeNode)
	walk = func(n treeNode) {
		if n.Kind == "file" && n.Path != "" {
			acc = append(acc, n.Path)
		}
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	walk(out.Tree)
	sort.Strings(acc)
	return acc, nil
}

// Body reads a memory's text.
func (c *Client) Body(ctx context.Context, path string) (string, error) {
	var out struct {
		Content string `json:"content"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/memories", url.Values{"path": {path}}, nil, &out)
	return out.Content, err
}

// Move is one file going to its canonical place.
type Move struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Merge bool   `json:"merge"`
	Why   string `json:"why,omitempty"`
}

// Move queues the moves (each folded into a file already at its target).
func (c *Client) Move(ctx context.Context, moves []Move) error {
	if len(moves) == 0 {
		return nil
	}
	type mv struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Merge bool   `json:"merge"`
	}
	var ms []mv
	for _, m := range moves {
		ms = append(ms, mv{m.From, m.To, true})
	}
	return c.do(ctx, http.MethodPost, "/v1/memories/move", nil, map[string]any{"namespace": c.Namespace, "moves": ms,
		"author": map[string]string{"name": "memory-organise", "email": c.author()}}, nil)
}

func (c *Client) author() string {
	if a := strings.TrimSpace(c.Author); a != "" {
		return a
	}
	return "memory-organise@localhost"
}

// Store is where the organiser keeps its counts between runs.
type Store interface {
	Get(key string) (string, bool)
	Set(key, value string)
}

// Organiser is the daily pass.
type Organiser struct {
	Files func(ctx context.Context) ([]string, error)
	Body  func(ctx context.Context, path string) (string, error)
	Move  func(ctx context.Context, moves []Move) error
	// Ask runs one Claude Code turn and returns its reply.
	Ask func(ctx context.Context, prompt string) (string, error)
	// MaxItems bounds the files one run asks about (40).
	MaxItems int
	Now      func() time.Time
}

// Report is what one run found and did.
type Report struct {
	Files       int
	OffTaxonomy int
	Duplicates  int
	Moved       []Move
	Refused     []string
	ByTopic     map[string]int
}

func (r Report) String() string {
	var topics []string
	for t, n := range r.ByTopic {
		topics = append(topics, fmt.Sprintf("%s %d", t, n))
	}
	sort.Strings(topics)
	return fmt.Sprintf("%d memory files (%s); %d off-taxonomy and %d likely duplicates found; %d moved into place, %d proposals refused",
		r.Files, strings.Join(topics, ", "), r.OffTaxonomy, r.Duplicates, len(r.Moved), len(r.Refused))
}

// duplicates are canonical files of one kind whose names say they are one
// subject: "priya" beside "priya-raman", "dr-chen" beside "dr-chen-wei".
func duplicates(files []string) []string {
	byDir := map[string][]string{}
	for _, f := range files {
		if !Canonical(f) || !strings.HasPrefix(f, "facts/") || strings.HasPrefix(f, "facts/context/") {
			continue
		}
		i := strings.LastIndex(f, "/")
		byDir[f[:i]] = append(byDir[f[:i]], strings.TrimSuffix(f[i+1:], ".md"))
	}
	seen := map[string]bool{}
	var out []string
	for dir, names := range byDir {
		for _, a := range names {
			for _, b := range names {
				if a != b && strings.HasPrefix(b, a+"-") && !seen[dir+"/"+a] {
					seen[dir+"/"+a] = true
					out = append(out, dir+"/"+a+".md")
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

const prompt = `You are organising an assistant's long-term memory (GitLoom). Every memory must live at ONE canonical path for its subject:
  facts/people/<full-name-slug>.md   one file per person (e.g. facts/people/priya-raman.md)
  facts/projects/<project>.md        one file per repo, product or piece of work (e.g. billing-api, mobile-app)
  facts/org/<topic>.md               the organisation's structure: leadership, teams, chat spaces
  facts/decisions/<topic>.md         decisions people made (who, when)
  facts/{self}/<topic>.md{pad}the operator themselves: identity, accounts, machine, setup, own preferences
  facts/reference/<topic>.md         where things live: links, docs, ids
  facts/feedback/<topic>.md          feedback on how the assistant works
  rules/<topic>.md                   standing rules from the operator or trusted people (privacy, autonomy, secrets, ...)
  incidents/meetings/<yyyy-mm-dd>-<slug>.md   one file per meeting
  incidents/<yyyy>/<mm>/<slug>.md    short-lived dated things: open tasks, pending requests
Slugs are lowercase words joined by '-', with no hash suffix. Prefer an EXISTING path when the subject already has one.

For each item below, choose where it belongs. Moving folds it into the target as a dated section, losing nothing.
Leave an item where it is (omit it) only if it already is the right canonical file.

EXISTING CANONICAL FILES:
%s

ITEMS (path, then the start of its text):
%s

Answer with ONLY this JSON: {"moves":[{"from":"<item path>","to":"<canonical path>","why":"<few words>"}]}`

// promptFor is the prompt with the operator's own folder filled in.
func promptFor(self string) string {
	pad := " "
	if n := 35 - len("facts/"+self+"/<topic>.md"); n > 0 {
		pad = strings.Repeat(" ", n)
	}
	return strings.NewReplacer("{self}", self, "{pad}", pad).Replace(prompt)
}

// Tick runs the pass once.
func (o *Organiser) Tick(ctx context.Context) (Report, error) {
	var r Report
	files, err := o.Files(ctx)
	if err != nil {
		return r, err
	}
	r.Files = len(files)
	r.ByTopic = map[string]int{}
	var canon, off []string
	for _, f := range files {
		r.ByTopic[Topic(f)]++
		if Canonical(f) {
			canon = append(canon, f)
		} else {
			off = append(off, f)
		}
	}
	dups := duplicates(files)
	r.OffTaxonomy, r.Duplicates = len(off), len(dups)
	items := append(append([]string{}, off...), dups...)
	maxItems := o.MaxItems
	if maxItems <= 0 {
		maxItems = 40
	}
	if len(items) > maxItems {
		items = items[:maxItems]
	}
	if len(items) == 0 || o.Ask == nil {
		return r, nil
	}
	var list strings.Builder
	for _, it := range items {
		body, err := o.Body(ctx, it)
		if err != nil {
			continue
		}
		body = strings.Join(strings.Fields(body), " ")
		if len(body) > 400 {
			body = body[:400] + "…"
		}
		fmt.Fprintf(&list, "- %s\n  %s\n", it, body)
	}
	reply, err := o.Ask(ctx, fmt.Sprintf(promptFor(selfDir()), strings.Join(canon, "\n"), list.String()))
	if err != nil {
		return r, fmt.Errorf("memory-organise: ask: %w", err)
	}
	moves, refused := validate(reply, items, files)
	r.Refused = refused
	if err := o.Move(ctx, moves); err != nil {
		return r, err
	}
	r.Moved = moves
	return r, nil
}

// validate keeps the moves that take one of the items to a canonical path
// other than its own; everything else is refused.
func validate(reply string, items, files []string) ([]Move, []string) {
	var out struct {
		Moves []Move `json:"moves"`
	}
	i, j := strings.Index(reply, "{"), strings.LastIndex(reply, "}")
	if i < 0 || j <= i || json.Unmarshal([]byte(reply[i:j+1]), &out) != nil {
		return nil, []string{"unreadable reply"}
	}
	asked := map[string]bool{}
	for _, it := range items {
		asked[it] = true
	}
	var moves []Move
	var refused []string
	moved := map[string]bool{}
	for _, m := range out.Moves {
		m.From, m.To = strings.TrimSpace(m.From), strings.TrimSpace(m.To)
		switch {
		case !asked[m.From]:
			refused = append(refused, m.From+": not an item")
		case moved[m.From]:
			refused = append(refused, m.From+": moved twice")
		case m.To == m.From:
		case !Canonical(m.To):
			refused = append(refused, m.From+" -> "+m.To+": not canonical")
		case strings.HasPrefix(m.To, "facts/context/"):
			refused = append(refused, m.From+" -> "+m.To+": loop logs are the daemon's")
		default:
			m.Merge = true
			moved[m.From] = true
			moves = append(moves, m)
		}
	}
	return moves, refused
}

// Subjects are the names of the subjects memory has a canonical file for
// (people, projects, org, decisions), as the extraction prompts list them:
// "priya raman (person)".
func Subjects(files []string) []string {
	kinds := map[string]string{"facts/people/": "person", "facts/projects/": "project", "facts/org/": "org",
		"facts/decisions/": "decision"}
	var out []string
	for _, f := range files {
		for dir, kind := range kinds {
			if strings.HasPrefix(f, dir) && Canonical(f) {
				name := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(f, dir), ".md"), "-", " ")
				out = append(out, name+" ("+kind+")")
			}
		}
	}
	sort.Strings(out)
	return out
}

// HealthNote is the weekly memory-health post: files per topic, how many are
// off the taxonomy, and the organiser's last run.
func HealthNote(files []string, lastOrganise string) string {
	by := map[string]int{}
	off := 0
	for _, f := range files {
		by[Topic(f)]++
		if !Canonical(f) {
			off++
		}
	}
	var topics []string
	for t, n := range by {
		topics = append(topics, fmt.Sprintf("%s %d", t, n))
	}
	sort.Strings(topics)
	var b strings.Builder
	fmt.Fprintf(&b, "Memory health (weekly): %d memory files, %d filed off the taxonomy.\n", len(files), off)
	b.WriteString("By topic: " + strings.Join(topics, ", ") + ".\n")
	if strings.TrimSpace(lastOrganise) != "" {
		b.WriteString("Last organiser run: " + lastOrganise + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
