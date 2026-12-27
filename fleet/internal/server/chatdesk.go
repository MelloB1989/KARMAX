package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/attach"
	"github.com/MelloB1989/karmax/fleet/internal/claudemodels"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The desk's own sessions in the chat API: a group sees and uses the ones its
// desk.* entries name, beside the chat sessions its access: is about.

// chatAnswer is to answer a session's question: chat.send for a chat session, desk.answer for a named one.
const chatAnswer custom.Access = allow.DeskAnswer

// deskAPI is the API of the desk that gives a for the sessions an entry names.
var deskAPI = map[custom.Access]string{
	custom.ChatView:   allow.DeskView,
	custom.ChatSend:   allow.DeskSend,
	chatAnswer:        allow.DeskAnswer,
	custom.ChatDelete: allow.DeskEnd,
}

// ledProject is the project a session is the lead of, "" for any other: as
// fleetd starts one (daemon.leadSession), and never one a member started.
func ledProject(s fleetapi.DeskSession) string {
	p, ok := strings.CutPrefix(s.Label, "lead ")
	if !ok || s.Owner != "" || !strings.HasPrefix(s.Name, "lead-") {
		return ""
	}
	return strings.TrimSpace(p)
}

// names says an entry for one of apis names s.
func (c chatRights) names(s fleetapi.DeskSession, apis ...string) bool {
	return slices.ContainsFunc(c.groups, func(g Grant) bool {
		return slices.ContainsFunc(g.Allow, func(r allow.Rule) bool { return slices.Contains(apis, r.API) && r.Names(s.Name, ledProject(s)) })
	})
}

// by is may, with the API that gives it. It is the one place that decides
// about a session: every route, a long poll and a stream ask it.
func (c chatRights) by(a custom.Access, s fleetapi.DeskSession) (api string, err error) {
	if c.admin {
		return string(a), nil
	}
	if api := deskAPI[a]; api != "" && c.names(s, api) {
		return api, nil
	}
	own := a
	if a == chatAnswer {
		own = custom.ChatSend
	}
	err = c.chats(own, s)
	if _, away := err.(notFound); away && c.names(s, allow.DeskView, allow.DeskSend, allow.DeskAnswer, allow.DeskEnd) {
		if api := deskAPI[a]; api != "" {
			a = custom.Access(api)
		}
		return "", c.refuse(a) // it is there for them, and this is not theirs to do
	}
	return string(own), err
}

// lists says the caller may ask for the list of sessions.
func (c chatRights) lists() bool { return c.has(custom.ChatView) || c.given(allow.DeskView) }

// given says a group of the caller's has an entry for api.
func (c chatRights) given(api string) bool {
	return slices.ContainsFunc(c.groups, func(g Grant) bool {
		return slices.ContainsFunc(g.Allow, func(r allow.Rule) bool { return r.API == api })
	})
}

// signed is text as it is said in s: one of the desk's own sessions has many
// who write to it, and is told which member of a group does.
func (c chatRights) signed(s fleetapi.DeskSession, text string) string {
	if api, err := c.by(custom.ChatSend, s); err != nil || api != allow.DeskSend {
		return text
	}
	return c.sign(text)
}

// sign is text with its writer's login in front. No line of it begins as the
// login of another would: a [ there is quoted.
func (c chatRights) sign(text string) string {
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n").Replace(strings.ToValidUTF8(text, ""))
	text = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
	return c.signature() + bracketLine.ReplaceAllString(text, "$1> [")
}

// bracketLine is the start of a line whose first visible character is a [.
var bracketLine = regexp.MustCompile(`(?m)^([\s\p{Z}\p{Cf}\p{M}]*)\[`)

// signedAnswers are answers with the login before one's own words, as signed does it.
func (c chatRights) signedAnswers(s fleetapi.DeskSession, in []fleetapi.ChatAnswerPart) []fleetapi.ChatAnswerPart {
	if api, err := c.by(chatAnswer, s); c.admin || err != nil || api != allow.DeskAnswer {
		return in
	}
	out := slices.Clone(in)
	for i, a := range out {
		if strings.TrimSpace(a.Text) != "" {
			out[i].Text = c.sign(a.Text)
		}
	}
	return out
}

func (c chatRights) signature() string {
	return "[" + strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '[' || r == ']' {
			return -1
		}
		return r
	}, c.login) + "] "
}

// chatQuestion is the question s asks now, nil when it asks none.
func chatQuestion(ctx context.Context, d ChatDesk, s fleetapi.DeskSession) (*fleetapi.ChatQuestion, error) {
	if s.Claude == "" || chatStatus(s) != fleetapi.ChatAsking {
		return nil, nil
	}
	q, err := d.Question(ctx, s.User, s.Claude)
	if err != nil {
		return nil, fmt.Errorf("question of %s: %w", s.Name, err)
	}
	return q, nil
}

// deskCommand is what a session that desk.create starts runs: unlike a chat
// session it may ask with AskUserQuestion, which desk.answer answers.
const deskCommand = "claude --disallowedTools ExitPlanMode"

// createRule is an entry for desk.create, and the OS user its sessions run as.
type createRule struct {
	allow.Rule
	user string
}

func (c chatRights) creates() (rules []createRule) {
	for _, g := range c.groups {
		for _, r := range g.Allow {
			if r.API == allow.DeskCreate && (g.User != "" || g.AsOperator) {
				rules = append(rules, createRule{r, g.User})
			}
		}
	}
	return rules
}

// folderMost is how many folders are listed.
const folderMost = 500

// chatFolder is a folder desk.create opens: its name for the caller, its path, and the entry.
type chatFolder struct {
	name, path string
	rule       createRule
}

// places are the folders the caller may start a session in, by name: each of
// their entries' dirs and what is right below it. Two of one name are told
// apart by the folder they are in.
func (c chatRights) places() (out []chatFolder) {
	seen := map[string]bool{}
	add := func(p string, r createRule) {
		real, _ := realDir(p)
		if real == "" || oddDir(real) != nil || seen[real] || len(out) >= folderMost ||
			!slices.ContainsFunc(r.Dirs, func(d string) bool { return within(real, d) }) { // a link that leads out
			return
		}
		seen[real] = true
		out = append(out, chatFolder{path: real, rule: r})
	}
	for _, r := range c.creates() {
		for _, d := range r.Dirs {
			add(d, r)
			below, _ := os.ReadDir(d)
			for _, e := range below {
				if !strings.HasPrefix(e.Name(), ".") {
					add(filepath.Join(d, e.Name()), r)
				}
			}
		}
	}
	name := func(p string, parts int) string {
		l := strings.Split(strings.Trim(p, "/"), "/")
		return strings.Join(l[max(0, len(l)-parts):], "/")
	}
	for i := range out {
		n := 1
		for ; n < 32 && slices.ContainsFunc(out, func(o chatFolder) bool { return o.path != out[i].path && name(o.path, n) == name(out[i].path, n) }); n++ {
		}
		out[i].name = name(out[i].path, n)
	}
	slices.SortFunc(out, func(a, b chatFolder) int { return strings.Compare(a.name, b.name) })
	return out
}

func (c chatRights) folders(d ChatDesk) (any, error) {
	if !c.admin && len(c.creates()) == 0 {
		return nil, c.refuse(allow.DeskCreate)
	}
	out := fleetapi.ChatFolders{Folders: []fleetapi.ChatFolder{}}
	for _, p := range c.places() {
		f := fleetapi.ChatFolder{Name: p.name, Models: p.rule.Models}
		if w, ok := d.(chatSwitcher); ok {
			f.May = mayOf([]allow.Rule{p.rule.Rule}, w.Models())
		}
		out.Folders = append(out.Folders, f)
	}
	return out, nil
}

// named is in with its folder's path, and with a name made of its title when
// it has none: what the entry's first pattern begins with, the title in small
// letters and digits, and a number when all has a session by that name.
func (c chatRights) named(in fleetapi.ChatCreate, all []fleetapi.DeskSession) (fleetapi.ChatCreate, error) {
	prefix := "desk-"
	if in.Folder != "" {
		if in.Dir != "" {
			return in, badRequest{errors.New("give folder or dir, not both")}
		}
		l := c.places()
		i := slices.IndexFunc(l, func(p chatFolder) bool { return p.name == in.Folder })
		if i < 0 {
			return in, forbidden{fmt.Errorf("folder %q is not one of yours (GET %s)", in.Folder, fleetapi.PathChatFolders)}
		}
		in.Dir = l[i].path
		if in.Name == "" && !c.admin {
			var ok bool
			if prefix, ok = namePrefix(l[i].rule.Sessions.List()); !ok {
				return in, badRequest{fmt.Errorf("give a name: yours are %s", strings.Join(l[i].rule.Sessions.List(), ", "))}
			}
		}
	}
	if in.Name != "" {
		return in, nil
	}
	word := strings.Trim(notName.ReplaceAllString(strings.ToLower(in.Title), "-"), "-")
	if word == "" {
		word = strings.Trim(notName.ReplaceAllString(strings.ToLower(filepath.Base(in.Dir)), "-"), "-")
	}
	if word == "" {
		word = "session"
	}
	for n := 1; ; n++ {
		end := ""
		if n > 1 {
			end = fmt.Sprint("-", n)
		}
		in.Name = prefix + strings.TrimRight(word[:min(len(word), max(1, nameMost-len(prefix)-len(end)))], "-") + end
		if !slices.ContainsFunc(all, func(s fleetapi.DeskSession) bool { return s.Name == in.Name }) {
			return in, nil
		}
	}
}

// nameMost is how long the desk lets a name be.
const nameMost = 40

var (
	notName    = regexp.MustCompile(`[^a-z0-9]+`)
	plainStart = regexp.MustCompile(`^([a-zA-Z0-9]+[-_])+\*$`)
)

// namePrefix is what the first of an entry's patterns that ends in * begins
// with; for * alone it is desk-.
func namePrefix(patterns []string) (string, bool) {
	for _, p := range patterns {
		if p == "*" {
			return "desk-", true
		}
		if plainStart.MatchString(p) && len(p) <= 30 {
			return strings.TrimSuffix(p, "*"), true
		}
	}
	return "", false
}

// starts is where and as whom the caller may start a session by in's name:
// by one entry of one group, all of whose limits it fits.
func (c chatRights) starts(in fleetapi.ChatCreate, all []fleetapi.DeskSession) (dir, user string, err error) {
	if err := oddDir(in.Dir); err != nil {
		return "", "", err
	}
	if c.admin {
		return in.Dir, "", nil
	}
	rules := c.creates()
	if len(rules) == 0 {
		return "", "", c.refuse(allow.DeskCreate)
	}
	real, outside := realDir(in.Dir)
	why := error(forbidden{fmt.Errorf("name %q is not one that desk.create gives you", in.Name)})
	found := false
	for _, r := range rules {
		open := 0
		for _, s := range all {
			if strings.EqualFold(s.Owner, c.login) && len(s.Groups) == 0 && r.Names(s.Name, "") {
				open++
			}
		}
		switch {
		case !r.Names(in.Name, ""):
		case real == "" || !slices.ContainsFunc(r.Dirs, func(d string) bool { return within(real, d) }):
			why = outside
		case r.Models != nil && in.Model == "":
			why = badRequest{fmt.Errorf("name a model: yours are %s", strings.Join(r.Models, ", "))}
		case in.Model != "" && !allow.Has(r.Models, in.Model):
			why = forbidden{fmt.Errorf("model %q is not one of yours", in.Model)}
		case in.Effort != "" && (r.Efforts == nil || !allow.Has(r.Efforts, in.Effort)):
			why = forbidden{fmt.Errorf("effort %q is not one you may set", in.Effort)}
		case open >= r.MaxOpen():
			why = tooMany{fmt.Errorf("%s has %d of these sessions open, the most there may be: end one first", c.login, open)}
		case found && r.user != user:
			return "", "", conflict{fmt.Errorf("several of your groups give you name %q in dir %q, and run it as different OS users", in.Name, in.Dir)}
		default:
			found, user = true, r.user
		}
	}
	if !found {
		return "", "", why
	}
	return real, user, oddDir(real)
}

var deskStarts sync.Map // login → chan

// deskStart starts a session of the desk by a name the caller chose. It has
// an owner and no groups: access: gives nobody anything of it, desk.* does.
func deskStart(r *http.Request, d ChatDesk, in fleetapi.ChatCreate, files *chatFiles) (any, error) {
	usedAPI(r, allow.DeskCreate)
	title := strings.Fields(strings.ToLower(desk.CleanLabel(in.Title)))
	switch {
	case in.Folder == "" && strings.TrimSpace(in.Name) == "" || in.Name != "" && strings.TrimSpace(in.Name) == "":
		return nil, badRequest{errors.New("name is blank")}
	case len(title) > 0 && title[0] == "lead":
		return nil, badRequest{errors.New(`title: "lead …" is what fleetd calls a project's lead`)}
	case in.Model != "" && !chatModel.MatchString(in.Model):
		return nil, badRequest{fmt.Errorf("model %q: want a model's name or alias: letters, digits, . _ and -", in.Model)}
	case in.Effort != "" && !slices.Contains(claudemodels.Efforts, in.Effort):
		return nil, badRequest{fmt.Errorf("effort %q: want one of %s", in.Effort, strings.Join(claudemodels.Efforts, ", "))}
	}
	// A login's count and the start it allows are one, and nobody else waits for them.
	turn, _ := deskStarts.LoadOrStore(strings.ToLower(callerOf(r).Login), make(chan struct{}, 1))
	select {
	case turn.(chan struct{}) <- struct{}{}:
	case <-r.Context().Done():
		return nil, because(r.Context(), r.Context().Err())
	}
	done := sync.OnceFunc(func() { <-turn.(chan struct{}) })
	defer done()
	c, err := chatNow(r) // the body took its time
	if err != nil {
		return nil, err
	}
	l, err := d.Changes(r.Context(), "", 0)
	if err != nil {
		return nil, err
	}
	asked := in
	in, err = c.named(asked, l.Sessions)
	if err != nil {
		return nil, err
	}
	for _, own := range []string{"chat-", agentChatID, "lead-"} {
		if strings.HasPrefix(strings.ToLower(in.Name), own) {
			return nil, badRequest{fmt.Errorf("name %q: chat-, agent- and lead- are fleetd's own", in.Name)}
		}
	}
	dir, user, err := c.starts(in, l.Sessions)
	if err != nil {
		return nil, err
	}
	with, err := files.take(r, attach.At{}, in.Files)
	if err != nil {
		return nil, err
	}
	// Asked by the desk with its lock held, so it counts no sessions again.
	still := func() error {
		now, err := chatNow(r)
		if err != nil {
			return err
		}
		d, u, err := now.starts(in, nil)
		if err == nil && (d != dir || u != user || now.admin != c.admin) {
			err = conflict{errors.New("dir, or what your groups say of it, changed meanwhile: try again")}
		}
		return err
	}
	command := deskCommand
	if in.Model != "" {
		command += " --model " + in.Model
	}
	if in.Effort != "" {
		command += " --effort " + in.Effort
	}
	start := func() (fleetapi.DeskSession, error) {
		return d.Create(context.WithoutCancel(r.Context()), fleetapi.DeskCreate{Name: in.Name, Exact: true, Dir: dir, Command: command,
			Label: in.Title, User: user, Owner: c.login, Device: callerOf(r).StableID, Ready: still})
	}
	s, err := start()
	for try := 0; try < 5 && asked.Name == "" && errors.Is(err, desk.ErrTaken); try++ { // somebody else was quicker
		l.Sessions = append(l.Sessions, fleetapi.DeskSession{Name: in.Name})
		if in, err = c.named(asked, l.Sessions); err != nil {
			return nil, err
		}
		s, err = start()
	}
	done() // the first message may take a minute
	if err != nil {
		return nil, err
	}
	chatLog("chat: %q started desk session %s", c.login, s.Name)
	out := chatView(s)
	if strings.TrimSpace(in.Text) != "" || len(with) > 0 {
		text := in.Text
		if !c.admin {
			text = c.sign(text)
		}
		text, err := files.lay(r, deskAt(s), in.Text, text, with)
		if err == nil {
			err = d.Say(r.Context(), s.Name, text, still)
		}
		if err != nil {
			chatLog("chat: %q's first message to session %s was not delivered: %v", c.login, s.Name, err)
			out.Warning = "the session runs, but its first message was not delivered: " + chatErr(r, err).Error()
		} else {
			files.sent(deskAt(s), with)
			out.Status = fleetapi.ChatWorking
		}
	}
	return out, nil
}
