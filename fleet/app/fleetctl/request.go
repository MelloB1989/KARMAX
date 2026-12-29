package fleetctl

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

var requestUsage = `usage: fleetctl request <role|person> --kind question|approval|uat|review|blocked|update|deploy|live "<text>"
         [--body TEXT] [--choice id=label]... [--reason id]... [--danger id]... [--suggest id [--why TEXT]] [--topic T] [--about [type:]ref@version] [--link URL] [--key K]
         [--authority fleet|karmax|github] [--deadline 48h] [--urgent [--production]] [--holds T1,T2] [--project P] [--json]
       fleetctl request --kind fleet "<text>" [--body TEXT] [--link URL]
       fleetctl request ls [--all] [--project P] [--json]
       fleetctl request answer <id> [--choice ID] ["<text>"]
       fleetctl request withdraw <id>
       fleetctl request change <id> [--to <role|person>] [--body TEXT] [--holds T1,T2] ["<text>"]
A role is one of the project's contacts (fleetctl project show); operator is the fleet's admins. --reason names a choice
that needs words with it. --suggest names the choice you would take and --why says why in a line: people see it, and
nothing is chosen for it. A question with choices takes their own words too. The answer comes to whoever asked, as a message.
--holds names the plan tasks that wait for the answer; the others go on. When everybody was asked and nobody answered,
fleetd reminds them by day, those that ask it with --urgent every hour, with --production at night too. A review is
reminded of only when it --holds something. change asks anew, under a new number, with other words or somebody else.
--kind fleet is for what you need of the fleet itself: one more build host, a test sign-in, a broken agent. It goes to the
orchestrator, not to people.
What cannot be undone (delete, deploy, send, pay, merge) is asked with --kind approval, never as a question: a plain "yes"
in a chat answers a question. --danger names a choice that cannot be undone; fleetd refuses it in a question and with
--kind blocked, which asks for help and not for a decision, and so it does choices whose id decides something: ` + strings.Join(fleetapi.Deciding, ", ") + `;
or whose label says so in any form of: ` + strings.Join(fleetapi.DecidingWords, ", ") + `. The question's own text may have these words.`

func contactsFile(name string) ([]fleetapi.Contact, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	l := []fleetapi.Contact{}
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf(`%s: want [{"role":"owner","name":...,"login":...,"email":...,"github":...,"ask_about":[...],"order":1}]: %w`, name, err)
	}
	return l, nil
}

func requestCmd(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		return errors.New(requestUsage)
	}
	switch args[0] {
	case "ls":
		return requestLs(args[1:])
	case "answer", "withdraw":
		return requestEnd(args[0], args[1:])
	case "change":
		return requestChange(args[1:])
	}
	in, asJSON, err := requestOf(args, time.Now())
	if err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	in.From = sessionName()
	var out fleetapi.Request
	if err := c.Do("POST", fleetapi.PathRequests, in, &out); err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(out)
	}
	var to []string
	for _, p := range out.People {
		to = append(to, firstOf(p.Name, p.Login))
	}
	if out.Note != "" {
		fmt.Println(out.Note)
	} else if in.Kind == fleetapi.RequestFleet {
		fmt.Printf("%s has it; the answer comes to you as a message\n", strings.Join(to, ", "))
		return nil
	}
	word := "asked"
	if out.Existing {
		word = "asked before, nothing new was sent"
	}
	fmt.Printf("request %d: %s: %s\n", out.Request, word, strings.Join(to, ", "))
	for _, p := range out.People {
		if p.Error != "" && p.Chat == "" {
			fmt.Printf("  %s: %s\n", firstOf(p.Name, p.Login), p.Error)
		}
	}
	return nil
}

func firstOf(l ...string) string {
	for _, s := range l {
		if s != "" {
			return s
		}
	}
	return "-"
}

// requestOf reads a request's flags.
func requestOf(args []string, now time.Time) (in fleetapi.RequestAdd, asJSON bool, err error) {
	var about, suggest, why string
	var deadline time.Duration
	reasons, dangers := map[string]bool{}, map[string]bool{}
	_, pos, err := flags("request", args, func(fs *flag.FlagSet) {
		fs.StringVar(&in.Kind, "kind", "", "")
		fs.StringVar(&in.Body, "body", "", "")
		fs.StringVar(&in.Topic, "topic", "", "")
		fs.StringVar(&in.Link, "link", "", "")
		fs.StringVar(&in.Key, "key", "", "")
		fs.StringVar(&in.Authority, "authority", "", "")
		fs.StringVar(&in.Project, "project", "", "")
		fs.StringVar(&about, "about", "", "")
		fs.DurationVar(&deadline, "deadline", 0, "")
		fs.BoolVar(&in.Urgent, "urgent", false, "")
		fs.BoolVar(&in.Production, "production", false, "")
		fs.Func("holds", "", holdsInto(&in.Holds))
		fs.BoolVar(&asJSON, "json", false, "")
		fs.Func("choice", "", func(s string) error {
			id, label, _ := strings.Cut(s, "=")
			in.Choices = append(in.Choices, fleetapi.RequestChoice{ID: id, Label: label})
			return nil
		})
		fs.Func("reason", "", func(s string) error { reasons[s] = true; return nil })
		fs.Func("danger", "", func(s string) error { dangers[s] = true; return nil })
		fs.StringVar(&suggest, "suggest", "", "")
		fs.StringVar(&why, "why", "", "")
	})
	if err != nil {
		return in, false, err
	}
	if in.Kind == fleetapi.RequestFleet { // it goes to the orchestrator, whoever is named
		if len(pos) > 1 && (pos[0] == "operator" || pos[0] == "orchestrator") {
			pos = pos[1:]
		}
		pos = append([]string{""}, pos...)
	}
	if len(pos) < 2 || in.Kind == "" {
		return in, false, errors.New(requestUsage)
	}
	in.To, in.Title = pos[0], strings.Join(pos[1:], " ")
	if t, rest, more := strings.Cut(strings.TrimSpace(in.Title), "\n"); more && in.Body == "" {
		in.Title, in.Body = t, strings.TrimSpace(rest)
	}
	for i := range in.Choices {
		id := in.Choices[i].ID
		in.Choices[i].NeedsReason, in.Choices[i].Danger = reasons[id], dangers[id]
		delete(reasons, id)
		delete(dangers, id)
	}
	for id := range reasons {
		return in, false, fmt.Errorf("--reason %s: no --choice has this id", id)
	}
	if suggest != "" {
		i := slices.IndexFunc(in.Choices, func(c fleetapi.RequestChoice) bool { return c.ID == suggest })
		if i < 0 {
			return in, false, fmt.Errorf("--suggest %s: no --choice has this id", suggest)
		}
		in.Choices[i].Suggested, in.Choices[i].Why = true, why
	} else if why != "" {
		return in, false, errors.New("--why is the reason of --suggest <id>")
	}
	for id := range dangers {
		return in, false, fmt.Errorf("--danger %s: no --choice has this id", id)
	}
	if about != "" {
		a := fleetapi.RequestAbout{Ref: about}
		if i := strings.LastIndex(a.Ref, "@"); i >= 0 {
			a.Ref, a.Version = a.Ref[:i], a.Ref[i+1:]
		}
		if t, ref, ok := strings.Cut(a.Ref, ":"); ok && !strings.HasPrefix(ref, "//") {
			a.Type, a.Ref = t, ref
		}
		in.About = &a
	}
	if deadline != 0 {
		in.Deadline = now.Add(deadline)
	}
	return in, asJSON, nil
}

func requestLs(args []string) error {
	var all, asJSON bool
	var project string
	if _, _, err := flags("request ls", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&all, "all", false, "")
		fs.BoolVar(&asJSON, "json", false, "")
		fs.StringVar(&project, "project", "", "")
	}); err != nil {
		return err
	}
	q := url.Values{"project": {project}}
	if !all {
		q.Set("state", "open")
	}
	return getAndPrint(jsonFlag(asJSON), fleetapi.PathRequests+"?"+q.Encode(), func(raw json.RawMessage) error {
		var l fleetapi.RequestList
		if err := json.Unmarshal(raw, &l); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tKIND\tSTATE\tPROJECT\tASKED\tTITLE\tANSWER")
		for _, x := range l.Items {
			var to []string
			for _, p := range x.People {
				to = append(to, firstOf(p.Name, p.Login))
			}
			answer := ""
			if a := x.Answer; a != nil {
				answer = strings.TrimSpace(fmt.Sprintf("%s %s (%s, %s)", a.Choice, strings.Join(strings.Fields(a.Text), " "), firstOf(a.By.Name, a.By.Login), a.Surface))
			} else if x.Next != nil {
				answer = fmt.Sprintf("next: %s at %s", x.Next.Who, x.Next.At.Local().Format("Mon 15:04"))
			} else if !x.Remind.IsZero() {
				answer = "reminded at " + x.Remind.Local().Format("Mon 15:04")
			}
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", x.Request, x.Kind, firstOf(x.State, "told"), dash(x.Project), strings.Join(to, ", "), x.Title, answer)
		}
		return w.Flush()
	})
}

// holdsInto reads plan tasks, by commas or one by one.
func holdsInto(l *[]string) func(string) error {
	return func(s string) error {
		*l = append(*l, strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })...)
		return nil
	}
}

func requestChange(args []string) error {
	var in fleetapi.RequestChange
	_, pos, err := flags("request change", args, func(fs *flag.FlagSet) {
		fs.StringVar(&in.To, "to", "", "")
		fs.StringVar(&in.Body, "body", "", "")
		fs.Func("holds", "", holdsInto(&in.Holds))
	})
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return errors.New(requestUsage)
	}
	id, err := strconv.ParseInt(pos[0], 10, 64)
	if err != nil {
		return fmt.Errorf("request %q: want its number", pos[0])
	}
	in.Title = strings.Join(pos[1:], " ")
	c, err := newClient()
	if err != nil {
		return err
	}
	var out fleetapi.Request
	if err := c.Do("POST", fmt.Sprintf("%s%d/change", fleetapi.PathRequest, id), in, &out); err != nil {
		return err
	}
	var to []string
	for _, p := range out.People {
		to = append(to, firstOf(p.Name, p.Login))
	}
	fmt.Printf("request %d is request %d now: asked: %s\n", id, out.Request, strings.Join(to, ", "))
	return nil
}

func requestEnd(verb string, args []string) error {
	in := fleetapi.RequestReply{Surface: fleetapi.SurfaceCLI}
	_, pos, err := flags("request "+verb, args, func(fs *flag.FlagSet) {
		if verb == "answer" {
			fs.StringVar(&in.Choice, "choice", "", "")
		}
	})
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return errors.New(requestUsage)
	}
	id, err := strconv.ParseInt(pos[0], 10, 64)
	if err != nil {
		return fmt.Errorf("request %q: want its number", pos[0])
	}
	in.Text = strings.Join(pos[1:], " ")
	c, err := newClient()
	if err != nil {
		return err
	}
	var out fleetapi.Request
	if err := c.Do("POST", fmt.Sprintf("%s%d/%s", fleetapi.PathRequest, id, verb), in, &out); err != nil {
		return err
	}
	fmt.Printf("request %d is %s\n", id, out.State)
	return nil
}
