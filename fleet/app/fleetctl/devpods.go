package fleetctl

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

const devpodsUse = `usage: fleetctl devpods open [--repo R] [--resume [ID]] [--profile P] [--aws PROFILE]… [--no-aws] [--no-github]
                             [--google COMMAND]   COMMAND prints an authorized_user file: Google Drive, to read
                             [--google-also chat,calendar,mail]   with --google: these too, to read
       fleetctl devpods ls [--json]
       fleetctl devpods end ID       your chat
       fleetctl devpods end LOGIN    a person's devpod, for admins`

// devpodsCmd is `fleetctl devpods`: a chat in a devpod of its own (docs/DEVPODS.md).
func devpodsCmd(args []string) error {
	if len(args) == 0 {
		return errors.New(devpodsUse)
	}
	switch args[0] {
	case "open":
		return devpodsOpen(args[1:])
	case "ls":
		return devpodsLs(args[1:])
	case "end":
		_, pos, err := flags("devpods end", args[1:], func(*flag.FlagSet) {})
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return errors.New(devpodsUse)
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		return devpodsEnd(context.Background(), devpodsClient(c), pos[0])
	}
	return errors.New(devpodsUse)
}

// devpodsEnd ends one's own chat by its id, or, for an admin, destroys a person's devpod by their login.
func devpodsEnd(ctx context.Context, c *devpods.Client, which string) error {
	if !strings.HasPrefix(which, "agent-") {
		if err := c.Destroy(ctx, which); err != nil {
			return err
		}
		fmt.Println("the devpod of " + which + " is destroyed, for all of their chats; the chats and their backups stay theirs")
		return nil
	}
	err := c.End(ctx, which)
	var refused *devpods.StatusError
	if errors.As(err, &refused) && refused.Code == http.StatusNotFound {
		return fmt.Errorf("%w; an admin destroys another person's devpod by their login: fleetctl devpods end LOGIN", err)
	}
	if err != nil {
		return err
	}
	fmt.Println("ended; its folder in your devpod goes, and your other chats go on. The devpod is destroyed with the last one")
	return nil
}

func devpodsLs(args []string) error {
	return getAndPrint(args, devpods.PathList, func(raw json.RawMessage) error {
		var l devpods.List
		if err := json.Unmarshal(raw, &l); err != nil {
			return err
		}
		if len(l.Devpods) == 0 {
			fmt.Println("No devpod runs.")
		} else {
			w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(w, "WHO\tCHATS\tSTATE\tACCOUNT\tUSE\tSINCE\tLAST")
			for _, d := range l.Devpods {
				use := "-"
				if d.Use != nil {
					use = fmt.Sprintf("%.0f%%", *d.Use)
				}
				fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\t%s\t%s\n", d.Owner, d.Chats, d.State, dash(d.Account), use, clock(d.Since), clock(d.Last))
			}
			if err := w.Flush(); err != nil {
				return err
			}
		}
		if l.Waiting > 0 {
			fmt.Printf("%d waiting for a free one.\n", l.Waiting)
		}
		return nil
	})
}

func devpodsClient(c *client) *devpods.Client {
	h := http.Header{}
	if c.token != "" {
		h.Set("Authorization", "Bearer "+c.token)
	}
	if c.agent != "" {
		h.Set(identity.Header, c.agent)
	}
	return &devpods.Client{Base: c.base, Header: h}
}

// repoName is an owner/name or an address: it goes into a sentence to the model.
var repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~:/@-]{0,199}$`)

// askWhich is a --resume without an id; no chat has it for one.
const askWhich = "?"

func devpodsOpen(args []string) error {
	var repo, resume, profile, google, googleAlso string
	var aws repeated
	var noAWS, noGitHub bool
	args = slices.Clone(args)
	for i, a := range args { // --resume may stand alone, which the flags cannot say
		if (a == "--resume" || a == "-resume") && (i+1 == len(args) || strings.HasPrefix(args[i+1], "-")) {
			args[i] = "--resume=" + askWhich
		}
	}
	_, pos, err := flags("devpods open", args, func(fs *flag.FlagSet) {
		fs.StringVar(&repo, "repo", "", "")
		fs.StringVar(&resume, "resume", "", "")
		fs.StringVar(&profile, "profile", "", "")
		fs.Var(&aws, "aws", "")
		fs.BoolVar(&noAWS, "no-aws", false, "")
		fs.BoolVar(&noGitHub, "no-github", false, "")
		fs.StringVar(&google, "google", "", "")
		fs.StringVar(&googleAlso, "google-also", "", "")
	})
	switch {
	case err != nil:
		return err
	case len(pos) > 0:
		return errors.New(devpodsUse)
	case noAWS && len(aws) > 0:
		return errors.New("--aws and --no-aws: which one?")
	case repo != "" && resume != "":
		return errors.New("--repo is for a new chat: say it in the one you resume")
	case repo != "" && !repoName.MatchString(repo):
		return fmt.Errorf("%q is no repository", repo)
	case google != "" && len(strings.Fields(google)) == 0:
		return errors.New("--google: which command?")
	case googleAlso != "" && google == "":
		return errors.New("--google-also needs --google")
	}
	set := map[string]string{"drive": "read"}
	for _, key := range strings.FieldsFunc(googleAlso, func(r rune) bool { return r == ',' || r == ' ' }) {
		set[key] = "read"
	}
	if devpods.GoogleScopes(set) == nil {
		return fmt.Errorf("--google-also: %q has a service that is none of chat, calendar and mail", googleAlso)
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	dir, err := fleetDir(cmp.Or(c.tailnet, c.base))
	if err != nil {
		return err
	}
	t := &podTerm{c: devpodsClient(c), in: bufio.NewReader(os.Stdin), out: os.Stdout, dir: dir}
	t.opt = devpods.Options{Chat: resume, Profile: profile, Dir: filepath.Join(dir, "devpods"),
		Access: toShare(!noGitHub, !noAWS, aws), Confirm: t.confirm}
	if google != "" {
		t.opt.Access = append(t.opt.Access, devpods.Offered{Kind: devpods.Google, Set: set})
		t.opt.Kinds = map[string]devpods.Kind{devpods.Google: googleKind(strings.Fields(google))}
	}
	if resume == askWhich {
		if t.opt.Chat, err = t.which(context.Background()); err != nil {
			return err
		}
	}
	if err := t.agree(); err != nil {
		return err
	}
	return t.run(repo)
}

// toShare is what this machine can give: gh's token, and the keys of AWS
// profiles. fleetctl does not know which profile is a production's, so each
// needs the person's yes.
func toShare(github, aws bool, profiles []string) []devpods.Offered {
	var share []devpods.Offered
	if _, err := exec.LookPath("gh"); github && err == nil {
		share = append(share, devpods.Offered{Kind: devpods.GitHub})
	}
	if !aws {
		return share
	}
	if _, err := exec.LookPath("aws"); err != nil && len(profiles) == 0 {
		return share
	}
	if len(profiles) == 0 {
		profiles = []string{cmp.Or(os.Getenv("AWS_PROFILE"), "default")}
	}
	for _, p := range profiles {
		o := devpods.Offered{Kind: devpods.AWS, Name: p, Ask: true}
		if out, err := devpods.Run(context.Background(), "aws", "configure", "get", "region", "--profile", p); err == nil {
			if region := strings.TrimSpace(string(out)); regexp.MustCompile(`^[a-z0-9-]{1,40}$`).MatchString(region) {
				o.Set = map[string]string{"region": region}
			}
		}
		share = append(share, o)
	}
	return share
}

// googleKind gives a token for the services offered, to read, from the
// authorized_user file that command prints. The command is run as it is,
// without a shell.
func googleKind(command []string) devpods.Kind {
	return devpods.GoogleFrom(func(ctx context.Context) ([]byte, error) {
		return devpods.Run(ctx, command[0], command[1:]...)
	})
}

// podTerm is a plain chat with a devpod in a terminal: a line is a message.
type podTerm struct {
	c   *devpods.Client
	opt devpods.Options
	in  *bufio.Reader
	out io.Writer
	dir string         // this fleet's own
	sig chan os.Signal // nil: ctrl+c, once the chat is open

	mu      sync.Mutex // of all below, and of out
	h       *devpods.Chat
	status  devpods.Status
	line    bool // the cursor is behind text
	written map[string]string
	tools   map[string]string // the state that was shown, by id
	asked   map[string]devpods.Ask
	mine    []string // what was sent from here and did not come by yet
	unsent  []devpods.Note
	pending *question
	offline bool
	dialog  *devpods.Question // the chat's own question, while it is open
	choices []devpods.Choice  // the answers to its first questions
}

type question struct {
	what string
	yes  chan bool
}

// which asks which of the person's own chats to take up.
func (t *podTerm) which(ctx context.Context) (string, error) {
	chats, err := t.c.Chats(ctx)
	if err != nil {
		return "", err
	}
	if len(chats) == 0 {
		return "", errors.New("you have no chat to resume")
	}
	chats = chats[:min(len(chats), 20)]
	for i, c := range chats {
		last, when := "", "-"
		if c.Last != nil {
			last, when = c.Last.Text, clock(c.Last.Time)
		}
		ends := ""
		if u := devpods.BackupUntil(t.opt.Dir, c.ID); !u.IsZero() && time.Until(u) < 7*24*time.Hour {
			ends = "\n    its backup here is removed after " + u.Local().Format("2 Jan") + "; open the chat to keep it"
		}
		t.say(clip(strings.Join(strings.Fields(fmt.Sprintf("%2d  %s  %s  %s", i+1, when, cmp.Or(c.Title, c.ID), last)), " "), 150) + ends)
	}
	fmt.Fprintf(t.out, "Which one? [1-%d] ", len(chats))
	s, _ := t.in.ReadString('\n')
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 || n > len(chats) {
		return "", errors.New("no chat was chosen")
	}
	return chats[n-1].ID, nil
}

const agreedFile = "devpods.json"

func shared(access []devpods.Offered) (names []string) {
	for _, o := range access {
		name := strings.TrimSpace(o.Kind + " " + o.Name)
		if o.Kind == devpods.Google { // each service is a yes of its own
			for _, sv := range devpods.GoogleServices {
				if v, ok := o.Set[sv.Key]; ok {
					name += " " + sv.Key + ":" + v
				}
			}
		}
		names = append(names, name)
	}
	return names
}

// held is what a devpod was given and still has, from its record, the newest first.
func held(record []devpods.Record, now time.Time) (names []string) {
	for _, r := range record {
		if r.How == devpods.Wiped {
			break
		}
		name := podText(strings.TrimSpace(r.Kind + " " + r.Name))
		if r.How == devpods.Answered && r.Until != nil && r.Until.After(now) && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// agree asks, before the first use and when more is shared than was agreed to.
func (t *podTerm) agree() error {
	want := shared(t.opt.Access)
	var had []string
	file := filepath.Join(t.dir, agreedFile)
	if b, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(b, &had) // unreadable: ask again
	}
	if !slices.ContainsFunc(want, func(w string) bool { return !slices.Contains(had, w) }) {
		return nil
	}
	fmt.Fprintf(t.out, `This chat may ask this machine for: %s.
It gets a value when a command needs it, for an hour at the most; an AWS profile only after your yes here.
The values are in your own container, which all of your chats share and which goes with the last one. What Claude runs there can use them.
--no-github, --no-aws, --aws PROFILE, --google COMMAND and --google-also change what is shared. A backup of the chat is kept in %s.
Share it? [y/N] `, podText(strings.Join(want, ", ")), t.opt.Dir)
	s, err := t.in.ReadString('\n')
	if s = strings.ToLower(strings.TrimSpace(s)); s != "y" && s != "yes" {
		if err != nil {
			fmt.Fprintln(t.out)
		}
		return errors.New("nothing was shared and no chat was opened; --no-github --no-aws opens one without")
	}
	for _, w := range want {
		if !slices.Contains(had, w) {
			had = append(had, w)
		}
	}
	b, err := json.Marshal(had)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(t.dir, 0o700); err != nil {
		return err
	}
	return writeWhole(file, b, 0o600)
}

func (t *podTerm) run(repo string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.written, t.tools, t.asked = map[string]string{}, map[string]string{}, map[string]devpods.Ask{}
	if t.opt.Chat == "" {
		if t.opt.Profile == "" {
			names, err := t.c.Profiles(ctx)
			if err != nil {
				return err
			}
			switch len(names) {
			case 0:
				return errors.New("this fleet has no devpods for you")
			case 1:
				t.opt.Profile = names[0]
			default:
				return fmt.Errorf("--profile: one of %s", podText(strings.Join(names, ", ")))
			}
		}
		fmt.Fprint(t.out, "> ")
		for t.opt.Text == "" {
			s, err := t.in.ReadString('\n')
			t.opt.Text = strings.TrimSpace(s)
			if err != nil && t.opt.Text == "" {
				return nil
			}
		}
		if t.opt.Text == "/quit" {
			return nil
		}
		if repo != "" {
			t.opt.Text = "Work in the repository " + repo + ": clone it first if it is not here.\n\n" + t.opt.Text
		}
		t.mine = append(t.mine, t.opt.Text)
	}
	h, err := t.c.Open(ctx, t.opt)
	if err != nil {
		return err
	}
	t.h = h
	if t.opt.Chat != "" {
		past, err := h.History(ctx, 20)
		if err != nil {
			return err
		}
		for _, m := range past {
			if m.Role == "user" {
				t.say("> " + m.Text)
			} else if s := podWords(m); s != "" {
				t.say(s)
			}
		}
	}
	t.say("chat " + h.ID() + "; ctrl+c stops an answer, twice leaves; /wipe takes back what your devpod was given, for all of your chats")
	if a, err := h.Access(ctx); err == nil { // it only informs: the chat goes on without it
		if has := held(a.Record, time.Now()); len(has) > 0 {
			t.say("This chat uses your " + strings.Join(has, ", ") + " access, already in your devpod.")
		}
	}

	if t.sig == nil {
		t.sig = make(chan os.Signal, 2)
		signal.Notify(t.sig, os.Interrupt)
		defer signal.Stop(t.sig)
	}
	over := make(chan error, 1)
	go func() { over <- h.Stream(ctx, t.event) }()
	lines := make(chan string)
	go func() {
		defer close(lines)
		for {
			s, err := t.in.ReadString('\n')
			if s = strings.TrimSpace(s); s != "" {
				select {
				case lines <- s:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	notes := make(chan string, 20)
	go t.send(ctx, notes)

	leave := func() error {
		t.say("The chat goes on without you: fleetctl devpods open --resume " + h.ID() +
			"\nWhat your devpod got from this machine is wiped 10 minutes after the last of your chats is left. Your other chats go on. To end this one: fleetctl devpods end " + h.ID())
		return nil
	}
	var last time.Time
	for {
		select {
		case err := <-over:
			if err == nil {
				t.say("The chat has ended.")
			}
			return err
		case <-t.sig:
			if time.Since(last) < 3*time.Second {
				return leave()
			}
			last = time.Now()
			go t.stop(ctx)
		case s, ok := <-lines:
			if !ok || s == "/quit" {
				return leave()
			}
			if s == "/wipe" {
				go t.wipe(ctx)
				continue
			}
			if t.reply(s) {
				continue
			}
			if id, answers, took := t.choose(s); took {
				if answers != nil {
					go t.answer(ctx, id, answers)
				}
				continue
			}
			select {
			case notes <- s:
			default:
				t.say("Too many messages wait; this one was not sent.")
			}
		}
	}
}

// send says the lines in their order; /older and /fresh are the person's
// choice when the devpod is gone and its newest backup is not here.
func (t *podTerm) send(ctx context.Context, notes <-chan string) {
	for {
		var s string
		select {
		case <-ctx.Done():
			return
		case s = <-notes:
		}
		var err error
		switch s {
		case "/older":
			err = t.h.Resume(ctx, true)
		case "/fresh":
			for i := range t.unsent {
				t.unsent[i].Fresh = true
			}
		default:
			t.unsent = append(t.unsent, devpods.Note{Text: s})
		}
		for err == nil && len(t.unsent) > 0 {
			t.mu.Lock()
			t.mine = append(t.mine, t.unsent[0].Text)
			t.mu.Unlock()
			if err = t.h.Send(ctx, t.unsent[0]); err == nil {
				t.unsent = t.unsent[1:]
				continue
			}
			t.mu.Lock()
			t.mine = t.mine[:len(t.mine)-1]
			t.mu.Unlock()
		}
		switch {
		case err == nil || ctx.Err() != nil:
		case errors.Is(err, devpods.ErrOlderBackup):
			t.say("Not sent: " + err.Error() + ".\nOpen the chat where the newer one is, or type /older to go on from the older one, or /fresh to go on without the files.")
		case errors.Is(err, devpods.ErrNoBackup):
			t.say("Not sent: " + err.Error() + ".\nOpen the chat where the backup is, or type /fresh to go on without the files.")
		default:
			t.unsent = nil
			t.say("Not sent: " + err.Error())
		}
	}
}

func (t *podTerm) stop(all context.Context) {
	ctx, cancel := context.WithTimeout(all, 10*time.Second)
	defer cancel()
	stopped, err := t.h.Stop(ctx)
	var refused *devpods.StatusError
	switch {
	case all.Err() != nil:
	case errors.As(err, &refused) && refused.Code == http.StatusNotFound:
		t.say("This fleet cannot stop an answer. ctrl+c again leaves.")
	case err != nil:
		t.say("The answer was not stopped: " + err.Error() + ". ctrl+c again leaves.")
	case stopped:
		t.say("Stopped. ctrl+c again leaves.")
	default:
		t.say("ctrl+c again leaves.")
	}
}

// wipe takes back what the devpod was given, and says whether that is done.
func (t *podTerm) wipe(ctx context.Context) {
	how, err := t.h.Wipe(ctx)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		t.say("Not wiped: " + err.Error())
	case how == devpods.Wiped:
		t.say("Wiped for all of your chats: your devpod has nothing from this machine any more. They may ask again.")
	default:
		t.say("Ordered for all of your chats, not done yet: your devpod cannot be reached. It is wiped as soon as it can be, at the latest at " +
			time.Now().Add(devpods.WipeAfter).Format("15:04") + ".")
	}
}

// confirm asks for one profile's hour. The answer has its name in it, so that
// a line meant for the chat is never a yes.
func (t *podTerm) confirm(ctx context.Context, a devpods.Ask) bool {
	q := &question{what: cmp.Or(a.Name, a.Kind), yes: make(chan bool, 1)}
	t.mu.Lock()
	t.pending = q
	t.mu.Unlock()
	t.say(fmt.Sprintf("The chat asks for %s. Type \"yes %s\" to allow it in this chat for one hour, or \"no\".", strings.TrimSpace(a.Kind+" "+a.Name), q.what))
	defer func() {
		t.mu.Lock()
		t.pending = nil
		t.mu.Unlock()
	}()
	select {
	case yes := <-q.yes:
		return yes
	case <-ctx.Done():
		t.say("The question for " + q.what + " is over.")
		return false
	}
}

// reply says whether a line was the answer to confirm's question.
func (t *podTerm) reply(s string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pending == nil || s != "no" && s != "yes "+t.pending.what {
		return false
	}
	t.pending.yes <- s != "no"
	t.pending = nil
	return true
}

// podWords is what a message says beside its question, which is shown on its own while it is open.
func podWords(m devpods.Message) string {
	if m.Question != nil && !m.Question.Answered && !m.Question.Closed {
		return m.Said
	}
	return m.Text
}

// showQuestion shows the next question of the dialog. The caller holds mu.
func (t *podTerm) showQuestion() {
	q := t.dialog.Questions[len(t.choices)]
	t.sayLocked("? " + q.Text)
	for i, o := range q.Options {
		line := fmt.Sprintf("  %d  %s", i+1, o.Label)
		if o.About != "" {
			line += ": " + o.About
		}
		t.sayLocked(line)
	}
	if q.Multi {
		t.sayLocked("Type the numbers, as 1 3, or your own words.")
	} else {
		t.sayLocked("Type a number, or your own words.")
	}
}

// choose takes a line as the answer to the chat's question, if one is open.
// answers are there once each question of the dialog has one.
func (t *podTerm) choose(s string) (id string, answers []devpods.Choice, took bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dialog == nil || s == "/older" || s == "/fresh" {
		return "", nil, false
	}
	q := t.dialog.Questions[len(t.choices)]
	var c devpods.Choice
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' })
	for _, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil { // words, with a number in them or not
			c = devpods.Choice{Text: s}
			break
		}
		if n < 1 || n > len(q.Options) || !q.Multi && len(fields) > 1 {
			t.sayLocked("There is no such choice; nothing was answered.")
			return "", nil, true
		}
		if l := q.Options[n-1].Label; !slices.Contains(c.Choices, l) {
			c.Choices = append(c.Choices, l)
		}
	}
	if c.Text == "" && len(c.Choices) == 0 {
		return "", nil, true
	}
	t.choices = append(t.choices, c)
	if len(t.choices) < len(t.dialog.Questions) {
		t.showQuestion()
		return "", nil, true
	}
	id, answers = t.dialog.ID, t.choices
	t.dialog, t.choices = nil, nil
	return id, answers, true
}

func (t *podTerm) answer(ctx context.Context, id string, answers []devpods.Choice) {
	if err := t.h.Reply(ctx, id, answers); err != nil && ctx.Err() == nil {
		t.say("Not answered: " + err.Error())
	}
}

// say writes whole lines.
func (t *podTerm) say(s string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sayLocked(s)
}

func (t *podTerm) sayLocked(s string) {
	if t.line {
		fmt.Fprintln(t.out)
	}
	t.line = false
	fmt.Fprintln(t.out, podText(s))
}

// event shows what the stream brings.
func (t *podTerm) event(e devpods.Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch e.Name {
	case "delta":
		var d struct {
			ID, Text string
			New      bool
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return
		}
		if d.New || t.written[d.ID] == "" {
			if t.line {
				fmt.Fprintln(t.out)
			}
			t.written[d.ID] = ""
		}
		t.words(d.ID, d.Text)
	case "message":
		var m devpods.Message
		if json.Unmarshal(e.Data, &m) != nil {
			return
		}
		if m.Role == "user" {
			if m.Answers != "" { // the question's end says it
				return
			}
			if i := slices.Index(t.mine, m.Text); i >= 0 {
				t.mine = slices.Delete(t.mine, i, i+1)
			} else {
				t.sayLocked("> " + m.Text)
			}
			return
		}
		if m.Role != "assistant" {
			return
		}
		text := podWords(m)
		if had := t.written[m.ID]; had != "" && strings.HasPrefix(text, had) {
			t.words(m.ID, text[len(had):])
			fmt.Fprintln(t.out)
			t.line = false
		} else if text != "" {
			t.sayLocked(text)
		}
		delete(t.written, m.ID)
	case "tool":
		var u struct {
			ID, Tool, Text, State string
			Call                  *struct{ Name, Title, State string }
		}
		if json.Unmarshal(e.Data, &u) != nil {
			return
		}
		name, what, state := u.Tool, u.Text, u.State
		if u.Call != nil {
			name, what, state = u.Call.Name, u.Call.Title, u.Call.State
		}
		before, shown := t.tools[u.ID]
		if shown && before == state {
			return
		}
		t.tools[u.ID] = state
		what = clip(strings.Join(strings.Fields(what), " "), 120)
		if !shown {
			t.sayLocked("· " + name + " " + what)
		}
		if state == "failed" {
			t.sayLocked("· " + name + " failed: " + what)
		}
	case "status":
		var s devpods.Status
		if json.Unmarshal(e.Data, &s) != nil {
			return
		}
		was := t.status
		t.status = s
		if line := statusLine(s); line != "" && line != statusLine(was) {
			t.sayLocked(line)
		}
	case devpods.EventQuestion:
		var q devpods.Question
		if json.Unmarshal(e.Data, &q) != nil {
			return
		}
		switch {
		case q.Answered || q.Closed:
			if t.dialog != nil && t.dialog.ID == q.ID {
				t.dialog, t.choices = nil, nil
			}
			if line := "· the question is over"; q.Answer != "" {
				line = "· answered: " + q.Answer
				if q.By != nil {
					line += " (" + q.By.Name + ")"
				}
				t.sayLocked(line)
			} else if q.Closed {
				t.sayLocked(line)
			}
		case len(q.Questions) > 0 && (t.dialog == nil || t.dialog.ID != q.ID): // it comes again after a reconnect
			t.dialog, t.choices = &q, nil
			t.showQuestion()
		}
	case devpods.EventAccess:
		var a devpods.Ask
		if json.Unmarshal(e.Data, &a) == nil {
			t.asked[a.ID] = a
		}
	case devpods.EventAccessOver:
		var o devpods.Over
		if json.Unmarshal(e.Data, &o) != nil {
			return
		}
		if a, ok := t.asked[o.ID]; ok {
			delete(t.asked, o.ID)
			t.sayLocked("· " + strings.TrimSpace(a.Kind+" "+a.Name) + ": " + o.How)
		}
	case devpods.EventOffline:
		var p devpods.Problem
		_ = json.Unmarshal(e.Data, &p)
		t.offline = true
		t.sayLocked("offline, connecting again: " + p.Text)
	case devpods.EventOnline:
		if t.offline {
			t.offline = false
			t.sayLocked("connected again")
		}
	case devpods.EventProblem:
		var p devpods.Problem
		_ = json.Unmarshal(e.Data, &p)
		t.sayLocked("! " + p.Text)
	}
}

func (t *podTerm) words(id, s string) {
	t.written[id] += s
	fmt.Fprint(t.out, podText(s))
	if s != "" {
		t.line = !strings.HasSuffix(s, "\n")
	}
}

func statusLine(s devpods.Status) string {
	why := ""
	if s.Why != "" {
		why = ": " + s.Why
	}
	switch {
	case s.Devpod != nil && s.Devpod.State == devpods.Starting:
		return "The devpod is being made; this may take 2 to 3 minutes."
	case s.Status == "queued" && s.Place > 0:
		return fmt.Sprintf("Waiting for a free devpod: place %d%s", s.Place, why)
	case s.Status == "paused":
		return "Waiting" + why
	case s.Devpod != nil && s.Devpod.State == devpods.Lost:
		return "The devpod is gone. Your next message goes on in a new one, from the backup here."
	}
	return ""
}

// podText is text as a terminal may have it: what the model or the fleet writes moves no cursor and sets no title.
func podText(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			return -1
		}
		return r
	}, stripANSI(s))
}
