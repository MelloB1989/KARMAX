package workroute

import (
	"fmt"
	"testing"
	"time"
)

// The edge cases of the routing test of 24 December 2026, with invented words.
// The model's answers are written in by hand, near what the report says of
// each kind, so these test the rule and not the model.
type edge struct {
	kind, name string
	steps      []*step
}

const (
	hour = time.Hour
	days = 24 * time.Hour
)

var form = "Reminder: please fill in the attached form with your full name, your address and the date you can start, sign both pages and send it back before the end of the week."

var edges = []edge{
	// One person, two topics.
	{"one person, two topics", "rent, then a bike", []*step{
		say("wa:acme/asha", "Asha", "the office rent goes up in June", 0),
		say("wa:acme/asha", "Asha", "do you know a good bike shop?", 20*minute).chose(0, .11)}},
	{"one person, two topics", "a hire, then a printer", []*step{
		say("wa:acme/asha", "Asha", "the second interview went well", 0),
		say("wa:acme/asha", "Asha", "printer on two is jammed", 5*minute).chose(0, .09)}},
	{"one person, two topics", "back to the first", []*step{
		say("wa:acme/asha", "Asha", "the second interview went well", 0),
		say("wa:acme/asha", "Asha", "printer on two is jammed", 5*minute),
		say("wa:acme/asha", "Asha", "she can start on the first, if we offer today", 9*minute).chose(0, .92).scored(1, .06).joins(0)}},
	{"one person, two topics", "two rooms", []*step{
		say("wa:acme/ops", "Asha", "the van needs new tyres", 0),
		say("wa:acme/sales", "Asha", "the brochure has the old logo", 2*minute).chose(0, .07)}},
	{"one person, two topics", "a mail and a chat", []*step{
		say("mail:acme/t1", "Asha", "Quote for the stand at the fair", 0),
		say("wa:acme/asha", "Asha", "who locks up tonight?", 2*minute).chose(0, .05)}},

	// One project, two bugs.
	{"one project, two bugs", "login and export", []*step{
		say("wa:acme/web", "Ben", "login loops on the new phone build", 0),
		say("wa:acme/web", "Ben", "export to csv drops the last row", 12*minute).chose(0, .31)}},
	{"one project, two bugs", "the same screen", []*step{
		say("wa:acme/web", "Ben", "settings page: the save button does nothing", 0),
		say("wa:acme/web", "Cleo", "settings page: the avatar is stretched", 15*minute).chose(0, .58).linked(0)}},
	{"one project, two bugs", "two pull requests", []*step{
		say("gh:acme/web#7", "one", "Fix login loop", 0),
		say("gh:acme/web#8", "one", "Fix csv export", minute).chose(0, .22)}},
	{"one project, two bugs", "a report between", []*step{
		say("wa:acme/web", "Ben", "login loops on the new phone build", 0),
		say("wa:acme/web", "Ben", "export to csv drops the last row", 12*minute),
		say("wa:acme/web", "Ben", "it is the cookie, it is set for the wrong domain", 12*minute).chose(0, .90).scored(1, .10).joins(0)}},
	{"one project, two bugs", "another branch of the same words", []*step{
		say("wa:acme/web", "Ben", "the test for refunds is red", 0),
		say("wa:acme/web", "Cleo", "the test for invoices is red", 9*minute).chose(0, .49)}},

	// Two companies, the same words.
	{"two companies, same words", "the same sentence", []*step{
		say("wa:acme/ops", "Asha", "please send the signed contract today", 0),
		say("wa:globex/ops", "Ravi", "please send the signed contract today", 30*time.Second).chose(0, .99)}},
	{"two companies, same words", "the same person", []*step{
		say("wa:acme/ops", "Asha", "the invoice for March is missing", 0),
		say("wa:globex/ops", "Asha", "the invoice for March is missing", 3*minute).chose(0, .97)}},
	{"two companies, same words", "a mail and a chat", []*step{
		say("mail:acme/t1", "Asha", "Site down since nine", 0),
		say("wa:globex/ops", "Ravi", "site down since nine", minute).chose(0, .95)}},
	{"two companies, same words", "repositories of one name", []*step{
		say("gh:acme/web#7", "one", "Fix login", 0),
		say("gh:globex/web#7", "one", "Fix login", minute).chose(0, .95)}},
	{"two companies, same words", "two clients in one company's account", []*step{
		say("wa:acme/client-a", "Ravi", "please send the signed contract today", 0),
		say("wa:acme/client-b", "Mina", "please send the signed contract today", 30*time.Second).chose(0, .86).
			joins(0).knownWrong("a new item: they are two clients of one account, which the map cannot tell apart until the chats are mapped")}},

	// Mixed languages.
	{"mixed languages", "Hindi after English", []*step{
		say("wa:acme/ops", "Asha", "the water delivery did not come", 0),
		say("wa:acme/ops", "Ravi", "पानी कल सुबह आएगा", 7*minute).chose(0, .91).joins(0)}},
	{"mixed languages", "Hindi in Latin letters", []*step{
		say("wa:acme/ops", "Asha", "the water delivery did not come", 0),
		say("wa:acme/ops", "Ravi", "bol diya unko, kal pakka", minute).chose(0, .76).joins(0)}},
	{"mixed languages", "Spanish answers English", []*step{
		say("wa:acme/ops", "Asha", "is the van back from the garage?", 0),
		say("wa:acme/ops", "Luz", "sí, lista desde ayer", 6*minute).chose(0, .92).joins(0)}},
	{"mixed languages", "another matter in another language", []*step{
		say("wa:acme/ops", "Asha", "is the van back from the garage?", 0),
		say("wa:acme/ops", "Luz", "¿quién tiene la llave del archivo?", 6*minute).chose(0, .08)}},
	{"mixed languages", "a mail in German about a chat", []*step{
		say("wa:acme/ops", "Asha", "the lift inspection is due in May", 0),
		say("mail:acme/t1", "Jonas", "Prüftermin Aufzug im Mai", 30*minute).chose(0, .89).joins(0)}},
	{"mixed languages", "Tamil, then its translation", []*step{
		say("wa:acme/ops", "Mina", "மின்சாரம் இல்லை", 0),
		say("wa:acme/ops", "Mina", "no power, I mean", minute).chose(0, .95).joins(0)}},

	// One message about two things: it joins one and links the other.
	{"one message, two things", "both are answered", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Asha", "and is the caterer paid?", 9*minute),
		say("wa:acme/ops", "Ravi", "hall is booked, caterer is paid", 5*minute).chose(0, .93).scored(1, .91).joins(0).linked(1)}},
	{"one message, two things", "one more than the other", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Asha", "and is the caterer paid?", 9*minute),
		say("wa:acme/ops", "Ravi", "caterer is paid, will see about the other", 5*minute).chose(1, .96).scored(0, .88).joins(1).linked(0)}},
	{"one message, two things", "a summary of three", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Asha", "and is the caterer paid?", 9*minute),
		say("wa:acme/ops", "Asha", "badges are not printed yet", 9*minute),
		say("mail:acme/t1", "Ravi", "Hall, caterer and badges: all done", hour).chose(0, .94).scored(1, .90).scored(2, .87).joins(0).linked(1, 2)}},
	{"one message, two things", "an old one and a new one", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Ravi", "hall is booked. separately, my laptop died", 9*minute).chose(0, .92).joins(0)}},
	{"one message, two things", "it chooses neither", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Asha", "and is the caterer paid?", 9*minute),
		say("wa:acme/ops", "Ravi", "send me one list of everything still open", 9*minute).scored(0, .61).scored(1, .55).linked(0)}},

	// Forwards inside one company.
	{"forwards", "a mail put in a chat", []*step{
		say("mail:acme/t1", "Jonas", "Delivery note 88 has the wrong address", 0),
		say("wa:acme/ops", "Asha", "Fwd: Delivery note 88 has the wrong address", 4*minute).chose(0, .97).joins(0)}},
	{"forwards", "a chat put in another", []*step{
		say("wa:acme/ops", "Asha", "the gate code is not working", 0),
		say("wa:acme/guards", "Ravi", "from ops: the gate code is not working", 4*minute).chose(0, .96).joins(0)}},
	{"forwards", "with a question of its own", []*step{
		say("mail:acme/t1", "Jonas", "Delivery note 88 has the wrong address", 0),
		say("wa:acme/ops", "Asha", "see this from Jonas, can you call him?", 4*minute).chose(0, .90).joins(0)}},
	{"forwards", "into another mail thread", []*step{
		say("mail:acme/t1", "Jonas", "Delivery note 88 has the wrong address", 0),
		say("mail:acme/t2", "Asha", "Fwd: Delivery note 88 has the wrong address", 4*minute).chose(0, .98).joins(0)}},

	// Facts, and what only looks like one.
	{"facts", "the next week's meeting", []*step{
		say("cal:acme/weekly_1", "", "Weekly sync", 0),
		say("cal:acme/weekly_2", "", "Weekly sync", 2*days).chose(0, .97).linked(0)}},
	{"facts", "the same meeting moved", []*step{
		say("cal:acme/weekly_1", "", "Weekly sync", 0),
		say("cal:acme/weekly_1", "", "Weekly sync, now at four", hour).fact(0)}},
	{"facts", "the daily prompt", []*step{
		say("wa:acme/team", "Bot", "Good morning! What did you finish yesterday, what is next, and is anything in your way?", 0),
		say("wa:acme/team", "Bot", "Good morning! What did you finish yesterday, what is next, and is anything in your way?", days).chose(0, .98).
			joins(0).knownWrong("a new item: each day's prompt is about that day, and the model does not see it")}},
	{"facts", "a long reminder for another form", []*step{
		say("wa:acme/hr", "Mina", form, 0),
		say("wa:acme/hr", "Mina", form, 5*hour).chose(0, .94).
			joins(0).knownWrong("a new item: the second one is about another form, which its words do not say")}},
	{"facts", "a repeated text the model knows to be new", []*step{
		say("wa:acme/hr", "Mina", form, 0),
		say("wa:acme/hr", "Mina", form, 5*hour).chose(0, .60).linked(0)}},
	{"facts", "harbor #45 is a seat", []*step{
		say("gh:acme/harbor#45", "one", "Rename the harbor module", 0),
		say("wa:acme/ops", "Asha", "I sit at harbor #45, by the window", 6*minute).chose(0, .12)}},
	{"facts", "web#7 said in a chat, and meant", []*step{
		say("gh:acme/web#7", "one", "Fix login", 0),
		say("wa:acme/ops", "Ben", "web#7 is ready for a look", 6*minute).chose(0, .93).joins(0)}},
	{"facts", "the address of a pull request", []*step{
		say("gh:acme/web#7", "one", "Fix login", 0),
		say("wa:acme/ops", "Ben", "ready: https://github.com/acme/web/pull/7", 6*minute).fact(0)}},
	{"facts", "the address of another company's", []*step{
		say("gh:globex/web#7", "one", "Fix login", 0),
		say("wa:acme/ops", "Ben", "did you see https://github.com/globex/web/pull/7", 6*minute)}},
	{"facts", "one pull request, two logins", []*step{
		say("gh:acme/web#7", "one", "Fix login", 0),
		say("gh:acme/web#7", "two", "Fix login", minute).fact(0)}},
	{"facts", "a mail thread goes on", []*step{
		say("mail:acme/t1", "Jonas", "Delivery note 88", 0),
		say("mail:acme/t1", "Asha", "Re: Delivery note 88", 2*days).fact(0)}},
	{"facts", "a mail thread after a week", []*step{
		say("mail:acme/t1", "Jonas", "Delivery note 88", 0),
		say("mail:acme/t1", "Asha", "Re: Delivery note 88", 7*days).fact(0)}},
	{"facts", "a task's end", []*step{
		say("task:acme/t_1", "", "started", 0),
		say("task:acme/t_1", "", "finished", hour).fact(0)}},
	{"facts", "another task", []*step{
		say("task:acme/t_1", "", "fix the footer", 0),
		say("task:acme/t_2", "", "fix the footer", hour).chose(0, .90).linked(0)}},

	// Quotes.
	{"quotes", "by id, within the hour", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Asha", "and is the caterer paid?", 9*minute),
		say("wa:acme/ops", "Ravi", "me", 20*minute).quotes(0).fact(0)}},
	{"quotes", "by id, a day old, to start something else", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Ravi", "by the way, are you free for lunch?", days).quotes(0).chose(0, .19)}},
	{"quotes", "as text, two hours old, to start something else", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Ravi", "by the way, are you free for lunch?", 2*hour).quotesWords(0).
			fact(0).knownWrong("a new item: a fresh quote is taken as a fact, which was right 76 of 76 times on real messages")}},
	{"quotes", "as text, five days old, the same matter", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Ravi", "done now", 5*days).quotesWords(0).chose(0, .93).joins(0)}},
	{"quotes", "as text, of words said twice", []*step{
		say("wa:acme/ops", "Asha", "any news?", 0),
		say("wa:acme/ops", "Asha", "any news?", 3*hour).chose(0, .30),
		say("wa:acme/ops", "Ravi", "not yet", hour).quotesWords(1).chose(1, .40)}},
	{"quotes", "of a message in another chat", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/sales", "Ravi", "me", 5*minute).quotesWords(0).chose(0, .70).linked(0)}},
	{"quotes", "of a message that joined by judgement", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Asha", "the big one, for the fair", minute).chose(0, .80).joins(0),
		say("wa:acme/ops", "Ravi", "ok", hour).quotes(1).fact(0)}},
	{"quotes", "of a reply", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Ravi", "I will, tomorrow", 9*minute).quotesWords(0).fact(0),
		say("wa:acme/ops", "Asha", "thanks", 9*minute).quotesWords(1).fact(0)}},

	// Alarms, and objects that replace others.
	{"objects", "a flapping alarm", []*step{
		say("alarm:acme/cpu", "", "cpu is ALARM", 0),
		say("alarm:acme/cpu", "", "cpu is OK", 3*minute).with("clears", true).fact(0),
		say("alarm:acme/cpu", "", "cpu is ALARM", 3*minute).fact(0)}},
	{"objects", "two alarms of one cause", []*step{
		say("alarm:acme/cpu", "", "cpu is ALARM", 0),
		say("alarm:acme/latency", "", "latency is ALARM", minute).chose(0, .92).linked(0)}},
	{"objects", "a fix announced before the alarm fires", []*step{
		say("wa:acme/ops", "Ben", "restarting the database, expect noise", 0),
		say("alarm:acme/db", "", "db connections is ALARM", 4*minute).chose(0, .93).linked(0)}},
	{"objects", "a chat about an alarm", []*step{
		say("alarm:acme/db", "", "db connections is ALARM", 0),
		say("wa:acme/ops", "Ben", "looking at the db alarm now", 4*minute).chose(0, .95).joins(0)}},
	{"objects", "a renamed repository", []*step{
		say("gh:acme/web#7", "one", "Fix login", 0),
		say("gh:acme/site#7", "one", "Fix login", hour).chose(0, .91).linked(0)}},
	{"objects", "a pull request that replaces another", []*step{
		say("gh:acme/web#60", "one", "Fix login", 0),
		say("gh:acme/web#61", "one", "Fix login, replaces #60", hour).chose(0, .96).linked(0)}},
	{"objects", "a pull request closed, and opened under a new number", []*step{
		say("gh:acme/web#60", "one", "Fix login", 0).with("state", "closed"),
		say("gh:acme/web#64", "one", "Fix login", hour).chose(0, .89).linked(0)}},
	{"objects", "an alarm of another company's by the same name", []*step{
		say("alarm:acme/cpu", "", "cpu is ALARM", 0),
		say("alarm:globex/cpu", "", "cpu is ALARM", minute).chose(0, .95)}},
	{"objects", "a company's matter told in a chat nobody has mapped", []*step{
		say("mail:acme/t1", "Jonas", "Delivery note 88 has the wrong address", 0),
		say("wa:?new/ops", "Jonas", "delivery note 88 has the wrong address", 5*minute).chose(0, .96)}},
	{"objects", "a pull request a chat asked for", []*step{
		say("wa:acme/web", "Ben", "login loops on the new phone build", 0),
		say("gh:acme/web#7", "one", "Fix login loop", 3*hour).chose(0, .88).linked(0)}},
	{"objects", "a late notice of a merged pull request", []*step{
		say("gh:acme/web#7", "one", "Fix login", 0).with("state", "merged"),
		say("gh:acme/web#7", "two", "Fix login", 2*hour).with("state", "merged").fact(0)}},

	// Time.
	{"time", "small talk between two work messages", []*step{
		say("wa:acme/ops", "Asha", "the hall is double booked on Friday", 0),
		say("wa:acme/ops", "Ravi", "oh no", minute).chose(0, .80).joins(0),
		say("wa:acme/ops", "Asha", "I asked them for Saturday", minute).chose(0, .90).joins(0)}},
	{"time", "the same reply, ten minutes later", []*step{
		say("wa:acme/ops", "Asha", "the hall is double booked on Friday", 0),
		say("wa:acme/ops", "Ravi", "oh no", 10*minute).chose(0, .76).linked(0).knownWrong("a join: without the closeness it stays under the cut, and carries a link")}},
	{"time", "two minutes, to the second", []*step{
		say("wa:acme/ops", "Asha", "the hall is double booked on Friday", 0),
		say("wa:acme/ops", "Ravi", "oh no", 2*minute).chose(0, .75).joins(0)}},
	{"time", "close, but after another topic", []*step{
		say("wa:acme/ops", "Asha", "the hall is double booked on Friday", 0),
		say("wa:acme/ops", "Ravi", "printer is jammed", 9*minute),
		say("wa:acme/ops", "Asha", "oh no", minute).chose(0, .75).scored(1, .30).linked(0)}},
	{"time", "a follow-up four days later", []*step{
		say("wa:acme/ops", "Asha", "the hall is double booked on Friday", 0),
		say("wa:acme/ops", "Asha", "the hall is sorted, they gave us Saturday", 4*days).chose(0, .96).
			knownWrong("a join: items idle for three days are not offered; seven days gained one point")}},
	{"time", "a follow-up two days later", []*step{
		say("wa:acme/ops", "Asha", "the hall is double booked on Friday", 0),
		say("wa:acme/ops", "Asha", "the hall is sorted, they gave us Saturday", 2*days).chose(0, .96).joins(0)}},
	{"time", "a bare yes with two open questions", []*step{
		say("wa:acme/ops", "Asha", "who books the hall?", 0),
		say("wa:acme/ops", "Asha", "and is the caterer paid?", 9*minute),
		say("wa:acme/ops", "Ravi", "yes", 9*minute).chose(1, .66).scored(0, .52).linked(1)}},
}

func TestEdgeCases(t *testing.T) {
	if len(edges) != 70 {
		t.Errorf("%d cases, want 70", len(edges))
	}
	known := 0
	for _, e := range edges {
		t.Run(e.kind+"/"+e.name, func(t *testing.T) {
			g := newRig(t)
			// Eight open items per company that have nothing to do with it.
			var others []*step
			for _, company := range []string{"acme", "globex"} {
				for i := range 8 {
					others = append(others, say(fmt.Sprintf("wa:%s/other%d", company, i), "Omar",
						fmt.Sprintf("unrelated matter %d: order %d boxes of paper", i, 10+i), 3*minute))
				}
			}
			for i := range others {
				g.prefix = "other-"
				g.route(others, i)
			}
			g.prefix, g.keys = "", map[string][]int{}
			g.clock.Add(30 * minute)
			run(t, g, e.steps)
		})
		for _, s := range e.steps {
			if s.known != "" {
				known++
				t.Logf("known wrong: %s, %s. Right would be %s.", e.kind, e.name, s.known)
			}
		}
	}
	t.Logf("%d cases, %d of them known to go wrong", len(edges), known)
}
