package memsources

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
)

// GitHub reads what happened in each organisation: pull requests merged
// (with their reviews), issues opened and closed, and releases published.
// It asks GitHub one GraphQL query per window through gh, which carries the
// login, so an hour with nothing new costs one call.
type GitHub struct {
	// Orgs are the organisations read ("example-org").
	Orgs []string
	// GH runs gh with args and returns its standard output.
	GH func(ctx context.Context, args ...string) ([]byte, error)
	// Lag is how far behind now the search index is trusted to be complete
	// (15 minutes): the cursor never passes it, so nothing indexed late is skipped.
	Lag time.Duration
	// Window is how much time one query covers (12 hours); a window that
	// hits the search's page limit is halved.
	Window time.Duration
	Now    func() time.Time
}

func (g *GitHub) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g *GitHub) lag() time.Duration {
	if g.Lag <= 0 {
		return 15 * time.Minute
	}
	return g.Lag
}

// Chats is one per organisation, active up to the index's lag.
func (g *GitHub) Chats(context.Context) ([]chatmemory.Chat, error) {
	var out []chatmemory.Chat
	for _, o := range g.Orgs {
		if o = strings.TrimSpace(o); o != "" {
			out = append(out, chatmemory.Chat{ID: o, Name: "GitHub " + o, Kind: "organisation", IsGroup: true,
				LastMessageAt: g.now().Add(-g.lag())})
		}
	}
	return out, nil
}

const pageSize = 50

const ghQuery = `query($org:String!,$merged:String!,$opened:String!,$closed:String!){
merged: search(query:$merged,type:ISSUE,first:50){issueCount nodes{... on PullRequest{url number title body author{login} mergedAt mergedBy{login} repository{nameWithOwner} reviews(first:10){nodes{author{login} state}}}}}
opened: search(query:$opened,type:ISSUE,first:50){issueCount nodes{... on Issue{url number title body author{login} createdAt repository{nameWithOwner} assignees(first:5){nodes{login}} labels(first:5){nodes{name}}}}}
closed: search(query:$closed,type:ISSUE,first:50){issueCount nodes{... on Issue{url number title author{login} closedAt stateReason repository{nameWithOwner}}}}
organization(login:$org){repositories(first:20,orderBy:{field:PUSHED_AT,direction:DESC}){nodes{nameWithOwner releases(first:3,orderBy:{field:CREATED_AT,direction:DESC}){nodes{name tagName publishedAt url author{login} description}}}}}
}`

type login struct {
	Login string `json:"login"`
}

type ghResult struct {
	Data struct {
		Merged struct {
			IssueCount int `json:"issueCount"`
			Nodes      []struct {
				URL        string    `json:"url"`
				Number     int       `json:"number"`
				Title      string    `json:"title"`
				Body       string    `json:"body"`
				Author     login     `json:"author"`
				MergedAt   time.Time `json:"mergedAt"`
				MergedBy   login     `json:"mergedBy"`
				Repository struct {
					Name string `json:"nameWithOwner"`
				} `json:"repository"`
				Reviews struct {
					Nodes []struct {
						Author login  `json:"author"`
						State  string `json:"state"`
					} `json:"nodes"`
				} `json:"reviews"`
			} `json:"nodes"`
		} `json:"merged"`
		Opened struct {
			IssueCount int `json:"issueCount"`
			Nodes      []struct {
				URL        string    `json:"url"`
				Number     int       `json:"number"`
				Title      string    `json:"title"`
				Body       string    `json:"body"`
				Author     login     `json:"author"`
				CreatedAt  time.Time `json:"createdAt"`
				Repository struct {
					Name string `json:"nameWithOwner"`
				} `json:"repository"`
				Assignees struct {
					Nodes []login `json:"nodes"`
				} `json:"assignees"`
				Labels struct {
					Nodes []struct {
						Name string `json:"name"`
					} `json:"nodes"`
				} `json:"labels"`
			} `json:"nodes"`
		} `json:"opened"`
		Closed struct {
			IssueCount int `json:"issueCount"`
			Nodes      []struct {
				URL         string    `json:"url"`
				Number      int       `json:"number"`
				Title       string    `json:"title"`
				Author      login     `json:"author"`
				ClosedAt    time.Time `json:"closedAt"`
				StateReason string    `json:"stateReason"`
				Repository  struct {
					Name string `json:"nameWithOwner"`
				} `json:"repository"`
			} `json:"nodes"`
		} `json:"closed"`
		Organization struct {
			Repositories struct {
				Nodes []struct {
					Name     string `json:"nameWithOwner"`
					Releases struct {
						Nodes []struct {
							Name        string    `json:"name"`
							TagName     string    `json:"tagName"`
							PublishedAt time.Time `json:"publishedAt"`
							URL         string    `json:"url"`
							Author      login     `json:"author"`
							Description string    `json:"description"`
						} `json:"nodes"`
					} `json:"releases"`
				} `json:"nodes"`
			} `json:"repositories"`
		} `json:"organization"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// Messages are the organisation's events after the cursor, oldest first. It
// walks forward one window at a time until a window holds something or it
// reaches the index's lag, so an empty stretch never makes the syncer skip
// ahead.
func (g *GitHub) Messages(ctx context.Context, chat chatmemory.Chat, after chatmemory.Cursor, limit int) ([]chatmemory.Message, error) {
	window := g.Window
	if window <= 0 {
		window = 12 * time.Hour
	}
	end := g.now().Add(-g.lag())
	from := after.At
	if from.IsZero() {
		from = end.Add(-window)
	}
	for from.Before(end) {
		to := from.Add(window)
		if to.After(end) {
			to = end
		}
		out, full, err := g.window(ctx, chat.ID, from, to)
		if err != nil {
			return nil, err
		}
		if full && to.Sub(from) > 10*time.Minute {
			window /= 2 // a page was cut off: look at less time
			continue
		}
		var fresh []chatmemory.Message
		for _, m := range out {
			if !after.Passed(m) {
				fresh = append(fresh, m)
			}
		}
		if len(fresh) > 0 {
			if len(fresh) > limit {
				fresh = fresh[:limit]
			}
			return fresh, nil
		}
		from = to
	}
	return nil, nil
}

func ghTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// window is one query over [from, to]; full reports a search that hit its page.
func (g *GitHub) window(ctx context.Context, org string, from, to time.Time) ([]chatmemory.Message, bool, error) {
	span := ghTime(from) + ".." + ghTime(to)
	raw, err := g.GH(ctx, "api", "graphql", "-f", "query="+ghQuery, "-f", "org="+org,
		"-f", "merged=org:"+org+" is:pr is:merged merged:"+span,
		"-f", "opened=org:"+org+" is:issue created:"+span,
		"-f", "closed=org:"+org+" is:issue is:closed closed:"+span)
	if err != nil {
		return nil, false, fmt.Errorf("github %s: %w", org, err)
	}
	var r ghResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, false, fmt.Errorf("github %s: unreadable answer: %w", org, err)
	}
	if len(r.Errors) > 0 && len(r.Data.Merged.Nodes)+len(r.Data.Opened.Nodes)+len(r.Data.Closed.Nodes) == 0 {
		return nil, false, fmt.Errorf("github %s: %s", org, r.Errors[0].Message)
	}
	full := r.Data.Merged.IssueCount > pageSize || r.Data.Opened.IssueCount > pageSize || r.Data.Closed.IssueCount > pageSize
	var out []chatmemory.Message
	in := func(t time.Time) bool { return !t.Before(from) && !t.After(to) }
	for _, p := range r.Data.Merged.Nodes {
		if p.URL == "" || !in(p.MergedAt) {
			continue
		}
		var reviews []string
		seen := map[string]bool{}
		for _, rv := range p.Reviews.Nodes {
			k := rv.Author.Login + " " + rv.State
			if rv.State == "COMMENTED" || seen[k] {
				continue
			}
			seen[k] = true
			reviews = append(reviews, rv.Author.Login+" "+strings.ToLower(strings.ReplaceAll(rv.State, "_", " ")))
		}
		text := fmt.Sprintf("[PR merged] %s#%d %q by %s, merged by %s", p.Repository.Name, p.Number, oneLine(p.Title),
			p.Author.Login, p.MergedBy.Login)
		if len(reviews) > 0 {
			text += "; reviews: " + strings.Join(reviews, ", ")
		}
		out = append(out, ghMessage(org, p.URL+"#merged", p.MergedAt, p.Author.Login, text, p.Body))
	}
	for _, i := range r.Data.Opened.Nodes {
		if i.URL == "" || !in(i.CreatedAt) {
			continue
		}
		text := fmt.Sprintf("[issue opened] %s#%d %q by %s", i.Repository.Name, i.Number, oneLine(i.Title), i.Author.Login)
		var as, ls []string
		for _, a := range i.Assignees.Nodes {
			as = append(as, a.Login)
		}
		for _, l := range i.Labels.Nodes {
			ls = append(ls, l.Name)
		}
		if len(as) > 0 {
			text += "; assigned to " + strings.Join(as, ", ")
		}
		if len(ls) > 0 {
			text += "; labels " + strings.Join(ls, ", ")
		}
		out = append(out, ghMessage(org, i.URL+"#opened", i.CreatedAt, i.Author.Login, text, i.Body))
	}
	for _, i := range r.Data.Closed.Nodes {
		if i.URL == "" || !in(i.ClosedAt) {
			continue
		}
		text := fmt.Sprintf("[issue closed] %s#%d %q (opened by %s)", i.Repository.Name, i.Number, oneLine(i.Title), i.Author.Login)
		if i.StateReason != "" {
			text += "; reason " + strings.ToLower(strings.ReplaceAll(i.StateReason, "_", " "))
		}
		out = append(out, ghMessage(org, i.URL+"#closed", i.ClosedAt, i.Author.Login, text, ""))
	}
	for _, repo := range r.Data.Organization.Repositories.Nodes {
		for _, rel := range repo.Releases.Nodes {
			if rel.URL == "" || !in(rel.PublishedAt) {
				continue
			}
			text := fmt.Sprintf("[release] %s %s %q published by %s", repo.Name, rel.TagName, oneLine(rel.Name), rel.Author.Login)
			out = append(out, ghMessage(org, rel.URL, rel.PublishedAt, rel.Author.Login, text, rel.Description))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].ID < out[j].ID
	})
	return out, full, nil
}

func ghMessage(org, id string, at time.Time, author, text, body string) chatmemory.Message {
	if b := oneLine(body); b != "" {
		if len(b) > 500 {
			b = b[:500] + "…"
		}
		text += ". Description: " + b
	}
	return chatmemory.Message{ID: id, Chat: org, Sender: author, SenderName: author, At: at, Content: text}
}

// Name: GitHub events carry the login.
func (g *GitHub) Name(context.Context, string) string { return "" }
