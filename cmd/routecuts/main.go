// routecuts measures the cuts by which events join a piece of work, on real
// events with labels. It routes them with the code and the wording the daemon
// uses, into a record of its own, and prints counts.
//
//	routecuts -events e.jsonl -labels l.jsonl -companies c.json -cache a.jsonl        what it would cost, no call made
//	routecuts … -pay                                                                  asks the decision model, and pays for it
//
// Every line of -events is {"id","kind","at","payload","meta"}, oldest first;
// of -labels {"event":id,"same":[ids],"maybe":[ids]}; -companies maps a
// mapping's name to a boundary. Answers are kept in -cache, so a run that
// stopped goes on, and other cuts cost only the questions that change. The
// files hold private messages: keep them out of the repository.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workroute"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// charsPerToken is on the low side for JSON of chat messages, so that the
// estimate is on the high side.
const charsPerToken = 3.0

type options struct {
	events, labels, companies, cache string
	pay                              bool
	maxTokens                        int64
	policy                           workroute.Policy
}

// ruleFlags are the rules being measured, each off unless its flag is given.
func ruleFlags(fs *flag.FlagSet, p *workroute.Policy) {
	fs.BoolVar(&p.Context, "context", false, "show the model the chat's previous messages, and per item whether it has one of this chat")
	fs.BoolVar(&p.ChatText, "chat-text", false, "read a chat message's words where its text field lacks them; say when there are none")
	fs.BoolVar(&p.QuoteIDFact, "quote-fact", false, "a reply naming a message of an item joins it as a fact; quoted words are a hint")
	fs.DurationVar(&p.Sticky, "sticky", 0, "in one chat, a message goes to the item last on in it within this time (0: off)")
	fs.BoolVar(&p.NoAskSystem, "no-ask-system", false, "never ask about system events")
	fs.IntVar(&p.Shortlist, "candidates", workroute.Shortlist, "how many items the question offers")
	fs.Func("unsure", "not new, not sure which: keep the message on the likeliest item of its chat, unsure; long sticky joins that share no rare word are unsure too", func(string) error {
		p.Unsure, p.UnsureNew, p.UnsureWithin, p.StickyUnsureWords = true, workroute.UnsureNew, workroute.UnsureWithin, workroute.StickyUnsureWords
		return nil
	})
	fs.Func("old", "keep one place of the shortlist for an old matter the message names", func(string) error {
		p.OldAfter = workroute.OldAfter
		return nil
	})
	boolFlag(fs, "unsure", "old")
}

// boolFlag lets the named Func flags be given without a value.
func boolFlag(fs *flag.FlagSet, names ...string) {
	for _, n := range names {
		f := fs.Lookup(n)
		f.Value = boolValue{f.Value}
	}
}

type boolValue struct{ flag.Value }

func (boolValue) IsBoolFlag() bool { return true }

func main() {
	o := options{policy: workroute.Tuned}
	flag.StringVar(&o.events, "events", "", "events, one JSON object a line, oldest first")
	flag.StringVar(&o.labels, "labels", "", "labels, one JSON object a line")
	flag.StringVar(&o.companies, "companies", "", "JSON object: mapping name to boundary")
	flag.StringVar(&o.cache, "cache", "", "file the answers are kept in")
	flag.BoolVar(&o.pay, "pay", false, "ask the model; without it nothing is sent")
	flag.Int64Var(&o.maxTokens, "max-tokens", 20_000_000, "stop before more tokens than this")
	flag.Float64Var(&o.policy.Join, "join", workroute.Join, "the cut for a join")
	flag.Float64Var(&o.policy.JoinJustBefore, "join-just-before", workroute.JoinJustBefore, "the cut right after a message of the item")
	ruleFlags(flag.CommandLine, &o.policy)
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var ask askFunc
	if o.pay {
		model := os.Getenv("KARMAX_WORK_MODEL")
		e, err := reflex.New(reflex.Config{Enabled: true, APIKey: os.Getenv("TYPESAFE_API_KEY"), Model: model, Timeout: 20 * time.Second}, zap.NewNop())
		if err == nil && e == nil {
			err = errors.New("TYPESAFE_API_KEY is not set")
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "routecuts:", err)
			os.Exit(1)
		}
		ask = e.Ask
	}
	if err := run(ctx, o, ask, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "routecuts:", err)
		os.Exit(1)
	}
}

type askFunc func(context.Context, any, jev.Questions) (*jev.Result, error)

func run(ctx context.Context, o options, ask askFunc, out io.Writer) error {
	events, byID, err := readEvents(o.events)
	if err != nil {
		return err
	}
	// A rule that depends on a field an event does not have would be measured
	// as never firing: say so, and stop.
	lacking, example := map[string]int{}, map[string]string{}
	for _, e := range events {
		for _, f := range workroute.Lacks(o.policy, e) {
			if lacking[f]++; example[f] == "" {
				example[f] = e.ID
			}
		}
	}
	if len(lacking) > 0 {
		var says []string
		for _, f := range slices.Sorted(maps.Keys(lacking)) {
			says = append(says, fmt.Sprintf("%d events lack %s (the first: %s)", lacking[f], f, example[f]))
		}
		return fmt.Errorf("a rule switched on depends on fields the events do not have: %s", strings.Join(says, "; "))
	}
	// The cuts are about what is said. An export from an install that signs
	// nothing, or from before the mark, would measure that nothing may join.
	unsigned := 0
	for _, e := range events {
		if e.Payload != nil && e.Payload[bus.PayloadSenderVerified] != true {
			e.Payload[bus.PayloadSenderVerified] = true
			unsigned++
		}
	}
	if unsigned > 0 {
		fmt.Fprintf(out, "%d of %d events do not say that their sender was verified; they are measured as if it was, and a daemon would only suggest for them\n", unsigned, len(events))
	}
	labels, err := readLabels(o.labels)
	if err != nil {
		return err
	}
	st, err := store.New(":memory:", zap.NewNop())
	if err != nil {
		return err
	}
	defer st.Close()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	var now time.Time
	clock := func() time.Time { return now }
	svc := work.New(st, work.Options{Mode: work.Shadow, Now: clock, Filter: safety.Mask})
	if len(events) > 0 {
		now = events[0].Timestamp
	}
	if err := readCompanies(ctx, o.companies, svc); err != nil {
		return err
	}
	b, err := openBook(o, ask, stop)
	if err != nil {
		return err
	}
	defer b.close()
	r := workroute.New(svc, st, workroute.Options{Decide: b.decide, Filter: safety.Mask, Policy: o.policy, Now: clock,
		Words: func(_ context.Context, id string) (workroute.Event, bool) {
			e, ok := byID[id]
			if !ok {
				return workroute.Event{}, false
			}
			ev, skip := workroute.FromBus(e)
			return ev, skip == ""
		}})
	m, err := r.Measure(ctx, events, labels, func(t time.Time) { now = t })
	m.Print(out)
	b.print(out)
	if why := context.Cause(ctx); why != nil {
		return why
	}
	return err
}

// book keeps the answers and the cost.
type book struct {
	o    options
	ask  askFunc
	stop context.CancelCauseFunc
	file *os.File

	mu       sync.Mutex
	answers  map[string]*jev.Result
	times    map[string]int // the same question put again in this run is another answer
	kept     int
	paid     int
	tokens   int64
	unasked  int
	estimate int64 // by length, of the questions not asked
	// Of the questions answered, from the cache or paid for: how many, and
	// the tokens they really took.
	answered   int
	realTokens int64
}

type entry struct {
	Key    string      `json:"key"`
	Result *jev.Result `json:"result"`
}

func openBook(o options, ask askFunc, stop context.CancelCauseFunc) (*book, error) {
	b := &book{o: o, ask: ask, stop: stop, answers: map[string]*jev.Result{}, times: map[string]int{}}
	if o.cache == "" {
		if ask != nil {
			return nil, errors.New("-pay needs -cache, so that no answer is paid for twice")
		}
		return b, nil
	}
	err := lines(o.cache, func(line []byte) error {
		var e entry
		if json.Unmarshal(line, &e) == nil && e.Result != nil { // the last line may be half written
			b.answers[e.Key] = e.Result
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if ask != nil {
		b.file, err = os.OpenFile(o.cache, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	} else {
		err = nil
	}
	return b, err
}

func (b *book) close() {
	if b.file != nil {
		b.file.Close()
	}
}

// errNoAnswer is the dry run's: the event starts an item, so the shortlists
// are as full as they can be and the estimate is the most it can cost.
var errNoAnswer = errors.New("not asked")

func (b *book) decide(ctx context.Context, state any, qs loopkit.Questions) (*loopkit.Decision, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	body, err := json.Marshal(map[string]any{"state": state, "questions": qs})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	key := hex.EncodeToString(sum[:])
	b.times[key]++
	if n := b.times[key]; n > 1 {
		key = fmt.Sprintf("%s#%d", key, n)
	}
	res := b.answers[key]
	switch size := int64(float64(len(body)) / charsPerToken); {
	case res != nil:
		b.kept++
		b.answered++
		b.realTokens += int64(res.Usage.InputTokens + res.Usage.OutputTokens)
	case b.ask == nil:
		b.unasked++
		b.estimate += size
		return nil, errNoAnswer
	case b.tokens+size > b.o.maxTokens:
		b.stop(fmt.Errorf("stopped at %d tokens, before -max-tokens; run it again with more to go on", b.tokens))
		return nil, context.Cause(ctx)
	default:
		raw, err := json.Marshal(qs)
		if err != nil {
			return nil, err
		}
		questions, err := reflex.ParseQuestions(raw)
		if err != nil {
			return nil, err
		}
		if res, err = b.ask(context.WithoutCancel(ctx), state, questions); err != nil {
			// A run with holes measures the holes.
			b.stop(fmt.Errorf("stopped: the model did not answer: %w; run it again to go on", err))
			return nil, err
		}
		b.paid++
		b.tokens += int64(res.Usage.InputTokens + res.Usage.OutputTokens)
		b.answered++
		b.realTokens += int64(res.Usage.InputTokens + res.Usage.OutputTokens)
		b.answers[key] = res
		line, err := json.Marshal(entry{key, res})
		if err == nil {
			_, err = b.file.Write(append(line, '\n'))
		}
		if err != nil {
			b.stop(fmt.Errorf("stopped: an answer could not be kept: %w", err))
			return nil, err
		}
	}
	d := &loopkit.Decision{Model: res.Model, Answers: map[string]loopkit.Answer{}}
	for id, a := range res.Answers {
		d.Answers[id] = loopkit.Answer{Type: loopkit.QuestionType(a.Type), Noul: a.Noul, Choice: a.Choice, Score: a.Score,
			Probabilities: a.Probabilities, Confidence: a.Confidence}
	}
	return d, nil
}

func (b *book) print(w io.Writer) {
	fmt.Fprintf(w, "\n%d answers from the cache, %d calls paid for, %d tokens\n", b.kept, b.paid, b.tokens)
	switch {
	case b.unasked > 0 && b.answered > 0:
		mean := b.realTokens / int64(b.answered)
		fmt.Fprintf(w, "NOT asked: %d questions, about %d tokens at %d each, the mean of the %d answered ones. The figures above are those of a model that does not answer them. Add -pay to ask.\n",
			b.unasked, mean*int64(b.unasked), mean, b.answered)
	case b.unasked > 0:
		// A model that never answers leaves every item with one message, so
		// these questions are shorter than real ones.
		fmt.Fprintf(w, "NOT asked: %d questions, more than %d tokens: no answered question says how big a real one is. The figures above are those of a model that never answers. Add -pay to ask.\n", b.unasked, b.estimate)
	}
}

func readEvents(path string) (events []bus.Event, byID map[string]bus.Event, err error) {
	byID = map[string]bus.Event{}
	err = lines(path, func(line []byte) error {
		var e struct {
			ID, Kind string
			At       time.Time
			Payload  map[string]any
			Meta     map[string]string
		}
		if err := json.Unmarshal(line, &e); err != nil {
			return err
		}
		if n := len(events); e.ID == "" || n > 0 && e.At.Before(events[n-1].Timestamp) {
			return fmt.Errorf("event %q has no id or is older than the one before it", e.ID)
		}
		ev := bus.Event{ID: e.ID, Kind: bus.EventKind(e.Kind), Timestamp: e.At, Payload: e.Payload, Meta: e.Meta}
		events, byID[e.ID] = append(events, ev), ev
		return nil
	})
	return events, byID, err
}

func readLabels(path string) (map[string]workroute.Label, error) {
	out := map[string]workroute.Label{}
	return out, lines(path, func(line []byte) error {
		var l struct {
			Event       string
			Same, Maybe []string
		}
		if err := json.Unmarshal(line, &l); err != nil {
			return err
		}
		out[l.Event] = workroute.Label{Same: l.Same, Maybe: l.Maybe}
		return nil
	})
}

func readCompanies(ctx context.Context, path string, svc *work.Engine) error {
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var all map[string]string
	if err := json.Unmarshal(raw, &all); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for ref, boundary := range all {
		if _, err := svc.SetMapping(ctx, ref, boundary); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

func lines(path string, each func([]byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(nil, 64<<20)
	for n := 1; s.Scan(); n++ {
		if len(s.Bytes()) == 0 {
			continue
		}
		if err := each(s.Bytes()); err != nil {
			return fmt.Errorf("%s line %d: %w", path, n, err)
		}
	}
	return s.Err()
}
