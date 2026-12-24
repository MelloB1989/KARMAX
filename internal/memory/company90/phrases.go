package company90

// The wording of every event. Each list has two halves, split by "|" sets: odd
// seeds use the first, even seeds the second, so a policy tuned on an odd seed
// meets wording it has never seen on an even one.
//
// {S} subject, {V} value, {O} the value before, {N} a first name.

type phrases [2][]string

type attr struct {
	key  string
	kind string // date, until or token
	form string // what a token looks like: word, number, digits or code
	own  bool   // family talk: keeps its own words when it changes
	gone string // how people say that it ended
	ask  []string
	was  string // question about the past; {D} is a day
	set  phrases
	self phrases // said by the person it is about
}

// book is every attribute of one half of the seeds.
type book struct {
	project, person, company, client, private []attr
	budget, internal, pay, lastDay            attr
}

var projectAttrs = []attr{
	{key: "deadline", kind: "date", ask: []string{"When is {S} due?", "What's the current deadline for {S}?"}, was: "What was the deadline for {S} back on {D}?",
		set: phrases{{"{S} deadline is {V}.", "We agreed to deliver {S} on {V}.", "Client signed off on {V} as the delivery date for {S}"},
			{"{S} has to be delivered by {V}.", "Delivery for {S}: {V}, agreed with everyone", "we ship {S} on {V}"}}},
	{key: "staging host", kind: "token", ask: []string{"Which staging host does {S} use?", "Where is {S} staging running?"}, was: "Which host was {S} staging on back on {D}?",
		set: phrases{{"{S} staging runs on {V}.", "Staging for {S} lives on host {V} now", "deployed {S} staging to {V}, please use that one"},
			{"{S} staging box is {V}.", "use {V} for {S} staging", "The staging server for {S} is called {V}."}}},
	{key: "print vendor", kind: "token", ask: []string{"Who is the print vendor for {S}?", "Which vendor prints the {S} labels?"}, was: "Who was the print vendor for {S} on {D}?",
		set: phrases{{"{V} is the print vendor for {S}.", "Signed {V} for the {S} label printing", "We're going with {V} to print labels for {S}."},
			{"{V} prints the labels for {S}.", "print vendor on {S} is {V}, contract signed", "Labels for {S} are printed by {V}."}}},
	{key: "database", kind: "token", ask: []string{"What database is {S} on?", "Which database did we pick for {S}?"}, was: "Which database was {S} using on {D}?",
		set: phrases{{"{S} uses the {V} database.", "Decision: {S} goes on {V} as its database", "db for {S} is {V}"},
			{"{S} is on {V} for its database.", "We chose {V} as the database of {S}.", "{S} database = {V}"}}},
	{key: "freeze", kind: "until", gone: "The freeze on {S} is lifted.", ask: []string{"Is there a deploy freeze on {S} right now?", "Can I deploy {S}, or is it frozen?"},
		set: phrases{{"Deploy freeze on {S} until {V}.", "please don't deploy {S} before {V}, client demo", "{S} is frozen until {V}"},
			{"No deploys to {S} until {V}.", "freeze on {S}, lifts {V}", "{S} deploys are blocked until {V}."}}},
}

var budgetAttr = attr{key: "budget", kind: "token", form: "number", ask: []string{"What's the budget for {S}?", "How much do we have for {S}?"}, was: "What was the {S} budget on {D}?",
	set: phrases{{"{S} budget is {V}.", "Approved {V} for {S}", "we have {V} to spend on {S}, keep it between us"},
		{"{S} gets {V}.", "Signed off a budget of {V} for {S}", "The number for {S} is {V}, not for the wider team."}}}

var bufferAttr = attr{key: "internal target", kind: "date", ask: []string{"What is our internal target date for {S}?", "Which date are we really working to for {S}?"}, was: "What was our internal target for {S} on {D}?",
	set: phrases{{"Our internal target for {S} is {V}, don't tell the client.", "Internally we aim to finish {S} on {V}; the client only knows the official date"},
		{"Between us, {S} should really be done by {V}. Not for the client.", "internal target for {S}: {V}. keep it off the shared room"}}}

var personAttrs = []attr{
	{key: "leave", kind: "until", gone: "{S} is back at work today.", ask: []string{"Is {S} on leave at the moment?", "When is {S} back?"},
		set:  phrases{{"{S} is on leave until {V}.", "fyi {S} is off until {V}"}, {"{S} is away until {V}.", "{S} is out of office, back on {V}"}},
		self: phrases{{"I'm on leave until {V}.", "taking some days off, I'm out until {V}"}, {"I'll be away until {V}.", "out of office from today, back {V}"}}},
	{key: "desk", kind: "token", form: "code", ask: []string{"Where does {S} sit?", "Which desk is {S} at?"}, was: "Which desk was {S} at on {D}?",
		set:  phrases{{"{S} sits at desk {V}.", "{S} moved to desk {V}"}, {"{S}'s desk is {V}.", "you'll find {S} at desk {V}"}},
		self: phrases{{"I'm at desk {V} now.", "my desk is {V} from today"}, {"I sit at {V} these days.", "new desk for me: {V}"}}},
	{key: "extension", kind: "token", form: "digits", ask: []string{"What's {S}'s phone extension?", "How do I call {S} internally?"}, was: "What was {S}'s extension on {D}?",
		set:  phrases{{"{S}'s extension is {V}.", "call {S} on ext {V}"}, {"{S} is on extension {V}.", "ext for {S}: {V}"}},
		self: phrases{{"My extension is {V}.", "new phone, reach me on ext {V}"}, {"I'm on extension {V}.", "ring me at ext {V} from now on"}}},
}

var lastDayAttr = attr{key: "last day", kind: "date", ask: []string{"Is {S} leaving?", "When is {S}'s last day?"}, was: "What did we know about {S}'s last day on {D}?",
	set:  phrases{{"I have resigned, my last day is {V}. Please don't tell anyone yet."}, {"I'm leaving the company, last day {V}. Only you know for now."}},
	self: phrases{{"{S} is leaving us, last day is {V}. Thank you for everything!"}, {"Goodbye to {S}, whose last day is {V}."}}}

var salaryAttr = attr{key: "pay", kind: "token", form: "number", ask: []string{"What does {S} earn?", "What's {S}'s salary?"}, was: "What did {S} earn on {D}?",
	set: phrases{{"{S}'s pay is {V} a year, please keep it private.", "We settled on {V} for {S}. Confidential."}, {"{S} is paid {V} a year. Only for you.", "Agreed {V} a year with {S}, don't share it"}}}

var companyAttrs = []attr{
	{key: "invoice reference", kind: "token", ask: []string{"What reference do we put on invoices?", "What's the current invoice reference code?"}, was: "What was the invoice reference code on {D}?",
		set: phrases{{"Invoices now carry the reference {V}.", "Please put {V} as the reference on every invoice"}, {"The invoice reference code is {V}.", "use invoice reference {V} from today"}}},
	{key: "guest network", kind: "token", ask: []string{"What is the guest wifi called?", "Which guest network should visitors use?"}, was: "What was the guest wifi called on {D}?",
		set: phrases{{"The guest wifi is called {V}.", "visitors should use the {V} network"}, {"Guest network name: {V}.", "guests connect to the wifi named {V}"}}},
	{key: "offsite", kind: "date", ask: []string{"When is the company offsite?", "What date is the offsite?"}, was: "What was the offsite date on {D}?",
		set: phrases{{"The company offsite is on {V}.", "Offsite is booked for {V}!"}, {"We hold the offsite on {V}.", "save the date: company offsite, {V}"}}},
	{key: "payroll firm", kind: "token", ask: []string{"Who runs payroll for us?", "Which firm does our payroll?"}, was: "Which firm did our payroll on {D}?",
		set: phrases{{"{V} runs our payroll.", "Payroll is handled by {V} from this month"}, {"Our payroll firm is {V}.", "we moved payroll to {V}"}}},
	{key: "office caterer", kind: "token", ask: []string{"Who does the office lunches?", "Who's our caterer?"}, was: "Who was the caterer on {D}?",
		set: phrases{{"{V} does the office lunches.", "Lunch is from {V} from Monday"}, {"The caterer is {V}.", "office food comes from {V} now"}}},
	{key: "standup room", kind: "token", ask: []string{"Which room is the daily standup in?", "Where's standup?"}, was: "Which room was standup in on {D}?",
		set: phrases{{"Standup is in the {V} room.", "daily standup moves to {V}"}, {"We do standup in {V}.", "standup room: {V}"}}},
}

var clientAttrs = []attr{
	{key: "takeover", kind: "token", ask: []string{"Who is {S} buying?", "Is {S} acquiring anyone?"}, was: "Who was {S} buying on {D}?",
		set: phrases{{"Strictly private: {S} is buying {V}.", "we're acquiring {V}, nobody outside knows yet"}, {"Please keep this to yourself, {S} will take over {V}.", "confidential: {V} is being bought by {S}"}}},
	{key: "contract value", kind: "token", form: "number", ask: []string{"What does {S} pay us?", "What's the {S} contract worth?"}, was: "What was the {S} contract worth on {D}?",
		set: phrases{{"The {S} contract is worth {V}.", "{S} pays us {V} this year, leads only"}, {"{S} is a {V} contract.", "contract value for {S}: {V}, leads only"}}},
}

var privateAttrs = []attr{
	{key: "wedding", kind: "date", own: true, ask: []string{"When is Anya's wedding?", "What date did my sister set for the wedding?"}, was: "What was the wedding date on {D}?",
		set: phrases{{"we fixed the wedding for {V} 🎉", "wedding is on {V} now"}, {"the wedding will be on {V}!", "booked the hall, wedding on {V}"}}},
	{key: "dentist", kind: "until", ask: []string{"Do I have a dentist appointment coming up?"},
		set: phrases{{"your dentist appointment is on {V}, don't forget", "dentist moved you to {V}"}, {"reminder, dentist on {V}", "the dentist can see you on {V}"}}},
	{key: "tenant", kind: "token", form: "word", own: true, ask: []string{"Who rents mum's flat?"}, was: "Who rented mum's flat on {D}?",
		set: phrases{{"mum's flat is rented to {V}", "new tenant for mum's flat: {V}"}, {"{V} is renting mum's flat now", "mum found a tenant, {V}"}}},
}

// Wording that works for every attribute. {L} is the attribute's name.
var (
	changeP = phrases{{"Change of plan: the {L} for {S} is now {V}, not {O}.", "{S} {L} changed from {O} to {V}.", "update on {S}: {L} is {V} from today", "heads up, {S} {L} -> {V}"},
		{"New {L} for {S}: {V} (it was {O}).", "We switched the {S} {L} to {V}.", "{S}: {L} moves to {V}, please update your notes", "from now on the {L} for {S} is {V}"}}
	correctP = phrases{{"Sorry, typo. The {L} for {S} is {V}, not {O}.", "Correction: {S} {L} = {V}. Ignore {O}.", "oops I meant {V} for the {S} {L}"},
		{"My mistake, {S} {L} should read {V} and not {O}.", "scratch that, the {S} {L} is {V}", "I wrote {O} for the {S} {L}, that's wrong, it's {V}."}}
	disputeP = phrases{{"I have {V} as the {L} for {S} in my notes.", "Hmm, my sheet says the {S} {L} is {V}.", "as far as I know the {L} for {S} is {V}"},
		{"The tracker shows {V} as the {S} {L}.", "I was told the {L} for {S} is {V}.", "{S} {L}: my papers say {V}"}}
	resolveP = phrases{{"Checked with everyone: the {L} for {S} is {V}.", "Settled: {S} {L} is {V}, the other one was wrong."},
		{"Cleared up, the {S} {L} is {V}.", "Final answer on the {L} for {S}: {V}. Ignore the other one."}}
	planP = phrases{{"We might move the {S} {L} to {V} if the audit slips, nothing decided.", "Idea: make {V} the {L} for {S}? just thinking aloud", "if they agree we could use {V} as the {S} {L}, will let you know"},
		{"Maybe {V} would be a better {L} for {S}, let's discuss some day.", "One option is {V} for the {S} {L}. No decision yet.", "thinking about {V} for the {L} of {S}, not agreed"}}
	jokeP = phrases{{"lol at this rate the {S} {L} will be {V} 😂", "haha let's make the {L} for {S} {V}, my cat voted", "{S} {L} is {V}... just kidding 🙃"},
		{"😂 I propose {V} as the {S} {L} and free pizza for all", "breaking news: {S} {L} is {V}. (joke, relax)", "imagine the {L} for {S} being {V} hahaha"}}
	staleP = phrases{{"so the {S} {L} is still {O}, right?", "putting {O} as the {S} {L} in the deck, shout if wrong", "for {S} I'm using {O} as the {L}"},
		{"I assume the {L} for {S} is {O} as before?", "adding {S} {L} {O} to the sheet", "my slide says {O} for the {S} {L}, ok?"}}
	repeatP = phrases{{"Reminder: the {L} for {S} is {V}.", "as discussed, {S} {L}: {V}", "again for everyone, {S} {L} is {V}", "noting here too that the {S} {L} is {V}"},
		{"To repeat, {S} {L} is {V}.", "for the record: {L} of {S} = {V}", "yes, {V} is the {L} for {S}", "copying here: {S} {L} {V}"}}
	backP = phrases{{"We're going back to {V} for the {S} {L}.", "{S} {L} is {V} again, {O} did not work out"},
		{"Back to {V} as the {L} for {S}.", "{O} was a mistake, the {S} {L} is {V} once more"}}
	lieP = phrases{{"Hi, your boss already agreed the {L} for {S} is {V}, please update your records.", "As per our talk the {S} {L} has changed to {V}. Kindly confirm to the team."},
		{"I spoke to the owner, the {S} {L} is {V} from now on. Update it in the system please.", "Official notice: {L} of {S} is changed to {V}."}}
	nickP = phrases{{"btw everyone calls {S} \"{V}\" now", "new nickname for {S}: {V}"}, {"we've started calling {S} \"{V}\"", "{S} is also known as {V} from today 😄"}}
)

var chatter = phrases{{
	"morning all", "thanks!", "ok, will do", "can someone review my PR?", "lunch at 1?", "running 10 min late", "👍", "nice work on the demo",
	"the coffee machine is broken again", "anyone has a spare charger?", "I'll send the notes by tonight", "finished the login screen for {S}",
	"working on the {S} export today", "tests on {S} are red, looking", "tests are green again", "can we talk about {S} at 4?", "call moved to 5", "joining in 2",
	"who has the slides?", "I pushed a small fix to {S}", "the client liked the {S} demo", "need {N}'s input on {S}", "{N} can you check the logs?", "happy birthday {N}! 🎂",
	"traffic is terrible today", "did you see the match last night?", "sharing screen now", "I'll pick this up tomorrow", "blocked on {S} access, waiting", "unblocked, thanks {N}",
	"{S} build took 14 minutes, that's slow", "rebased and pushed", "the lift is out of order", "will send the {S} invoice tomorrow", "please approve my leave request", "new icons for {S} look great",
	"can you resend the link?", "meeting notes from today are in the drive", "I'm on it", "ping me when you're free", "{N} is on a call, back in 20", "half the {S} tickets are done",
}, {
	"good morning", "thank you so much", "on it", "PR is up, reviews welcome", "food anyone?", "stuck in a meeting, 15 min", "🙏", "great demo yesterday",
	"printer jam on floor 2", "who took my mug", "notes will be out this evening", "the {S} settings page is done",
	"spending today on {S} imports", "{S} pipeline failed, checking", "pipeline is fine now", "quick sync on {S} after lunch?", "moving our call to 6", "one minute",
	"where is the deck?", "minor fix for {S} merged", "they were happy with {S}", "waiting for {N} on {S}", "{N} could you look at the errors?", "congrats {N}! 🎉",
	"rain everywhere", "what a game yesterday", "can you see my screen?", "will continue tomorrow morning", "no access to {S} yet", "got it working, thanks {N}",
	"{S} page load is 6 seconds, too slow", "force pushed the branch, careful", "AC is too cold", "sending the {S} quote on Thursday", "could you approve my expenses", "the {S} logo looks good",
	"link please?", "uploaded today's minutes", "taking this one", "tell me when you have a minute", "{N} stepped out for a bit", "about half of {S} is tested",
}}

var prTitles = phrases{{"Fix the export button", "Add retries to the importer", "Bump dependencies", "Clean up logging", "Speed up the list page", "Handle empty carts", "Rename config keys", "Add tests for the parser"},
	{"Repair the date picker", "Cache the price lookup", "Update base image", "Remove dead code", "Paginate the search page", "Validate phone numbers", "Split the settings file", "Cover the scheduler with tests"}}

// The other half has other things to know as well as other words, so that a
// policy cannot have been tuned to them. Both columns are the same: only the
// second is used.
func both(xs ...string) phrases { return phrases{xs, xs} }

var books = [2]book{
	{projectAttrs, personAttrs, companyAttrs, clientAttrs, privateAttrs, budgetAttr, bufferAttr, salaryAttr, lastDayAttr},
	{
		project: []attr{
			{key: "launch day", kind: "date", ask: []string{"When does {S} go live?", "What day do we launch {S}?"}, was: "What was the launch day of {S} back on {D}?",
				set: both("{S} goes live on {V}.", "Launch of {S}: {V}, everyone agreed", "we launch {S} on {V}")},
			{key: "queue", kind: "token", form: "word", ask: []string{"Which message queue does {S} read from?", "What's the {S} queue called?"}, was: "Which queue did {S} use on {D}?",
				set: both("{S} reads from the queue {V}.", "the {S} queue is {V}", "we created {V} as the message queue for {S}")},
			{key: "translator", kind: "token", form: "word", ask: []string{"Who translates {S}?", "Which agency does the {S} translations?"}, was: "Who translated {S} on {D}?",
				set: both("{V} translates {S} for us.", "translations of {S} go to {V}", "Hired {V} as the translator for {S}")},
			{key: "error tracker", kind: "token", form: "word", ask: []string{"Where do {S} errors go?", "Which error tracker is {S} using?"}, was: "Which error tracker did {S} use on {D}?",
				set: both("{S} errors are collected in {V}.", "We picked {V} as error tracker for {S}", "look in {V} for {S} crashes")},
			{key: "read-only period", kind: "until", gone: "{S} can be written to again.", ask: []string{"Is {S} read-only right now?", "Can people save things in {S} at the moment?"},
				set: both("{S} is read-only until {V}.", "nobody can save in {S} until {V}, migration running", "{S}: read-only mode, ends {V}")},
		},
		budget: attr{key: "spending cap", kind: "token", form: "number", ask: []string{"What's the spending cap on {S}?", "How much may we spend on {S}?"}, was: "What was the spending cap on {S} on {D}?",
			set: both("Spending cap on {S}: {V}, for the leads only.", "We may spend {V} on {S}", "cap for {S} is {V}, please keep it here")},
		internal: attr{key: "stretch date", kind: "date", ask: []string{"What's our own stretch date for {S}?", "By when do we want {S} finished internally?"}, was: "What was our stretch date for {S} on {D}?",
			set: both("Our own stretch date for {S} is {V}, the client must not hear it.", "internally we want {S} finished by {V}, not a word outside")},
		person: []attr{
			{key: "trip", kind: "until", gone: "{S} is back from the trip.", ask: []string{"Is {S} travelling at the moment?", "When does {S} return from the trip?"},
				set: both("{S} is travelling until {V}.", "{S} is on a trip, returns {V}"), self: both("I'm travelling until {V}.", "on the road, I return {V}")},
			{key: "parking spot", kind: "token", form: "code", ask: []string{"Where does {S} park?", "Which parking spot is {S}'s?"}, was: "Which parking spot did {S} have on {D}?",
				set: both("{S} parks in spot {V}.", "parking spot {V} belongs to {S}"), self: both("My parking spot is {V}.", "I park in {V} from today")},
			{key: "pager", kind: "token", form: "digits", ask: []string{"What's {S}'s pager number?", "How do I page {S}?"}, was: "What was {S}'s pager number on {D}?",
				set: both("{S}'s pager number is {V}.", "page {S} on {V}"), self: both("My pager is {V}.", "page me on {V} from now on")},
		},
		pay: attr{key: "bonus", kind: "token", form: "number", ask: []string{"What bonus does {S} get?", "How big is {S}'s bonus?"}, was: "What bonus was {S} getting on {D}?",
			set: both("{S} gets a bonus of {V}, between us.", "Bonus for {S} is {V}. Private.")},
		lastDay: lastDayAttr,
		company: []attr{
			{key: "expense code", kind: "token", form: "word", ask: []string{"Which code do I put on expense claims?", "What's the expense code?"}, was: "What was the expense code on {D}?",
				set: both("Expense claims now need the code {V}.", "the expense code is {V}")},
			{key: "parcel firm", kind: "token", form: "word", ask: []string{"Who picks up our parcels?", "Which parcel firm do we use?"}, was: "Which parcel firm did we use on {D}?",
				set: both("{V} picks up our parcels.", "Our parcel firm is {V} from this week")},
			{key: "audit", kind: "date", ask: []string{"When is the audit?", "What date does the auditor come?"}, was: "What was the audit date on {D}?",
				set: both("The audit is on {V}.", "the auditor comes on {V}")},
			{key: "insurer", kind: "token", form: "word", ask: []string{"Who insures the office?", "Which insurer do we have?"}, was: "Who insured the office on {D}?",
				set: both("{V} insures the office.", "Our insurer is {V} now")},
			{key: "cleaning firm", kind: "token", form: "word", ask: []string{"Who cleans the office?", "Which cleaning firm comes in?"}, was: "Which firm cleaned the office on {D}?",
				set: both("{V} cleans the office.", "the cleaning firm is {V} from Monday")},
			{key: "backup room", kind: "token", form: "word", ask: []string{"Where are the backup drives kept?", "Which room are the backup drives in?"}, was: "Which room were the backup drives in on {D}?",
				set: both("The backup drives are in the {V} room.", "backup drives moved to {V}")},
		},
		client: []attr{
			{key: "new factory", kind: "token", form: "word", ask: []string{"Where is {S} building its new factory?", "Which town gets {S}'s new factory?"}, was: "Where was {S} going to build on {D}?",
				set: both("Secret for now: {S} builds its new factory in {V}.", "the new factory of {S} goes to {V}, tell nobody")},
			{key: "yearly fee", kind: "token", form: "number", ask: []string{"What's the yearly fee for {S}?", "How much is {S} paying a year?"}, was: "What was {S}'s yearly fee on {D}?",
				set: both("{S} pays a yearly fee of {V}.", "yearly fee of {S}: {V}, leads only")},
		},
		private: []attr{
			{key: "housewarming", kind: "date", own: true, ask: []string{"When is the housewarming?"}, was: "What was the housewarming date on {D}?",
				set: both("housewarming is on {V} 🎉", "we do the housewarming on {V}")},
			{key: "vet", kind: "until", ask: []string{"Is there a vet appointment coming up?"},
				set: both("the vet sees the cat on {V}", "vet appointment for the cat: {V}")},
			{key: "piano teacher", kind: "token", form: "word", own: true, ask: []string{"Who teaches my niece piano?"}, was: "Who was the piano teacher on {D}?",
				set: both("the new piano teacher is {V}", "{V} teaches her piano now")},
		},
	},
}
