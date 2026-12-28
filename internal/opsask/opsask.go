// Package opsask puts one explicit decision to the operator on every chat
// channel KARMAX has for them at once — WhatsApp, Google Chat, any other
// channel marked operator — and takes the first answer from any of them.
//
// An ask is stored with a short code ("A7K2"). The operator answers on any
// channel with "approve A7K2", "deny A7K2 <reason>", "A7K2 yes", or by
// replying to the ask itself; the fleet TUI answers through the API. Deciding
// is a compare-and-set, so the first answer wins, every other channel gets one
// line saying who decided, and the requester learns through its callback URL
// or a long poll. An unanswered ask gets one reminder at half its life, then
// expires.
//
// Routine messages never come here: this is only for explicit asks.
package opsask

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Kind is what an ask is about.
type Kind string

const (
	KindMerge     Kind = "merge"
	KindSpec      Kind = "spec"
	KindMilestone Kind = "milestone"
	KindSecret    Kind = "secret"
	KindGeneric   Kind = "generic"
)

// States, as stored.
const (
	StatePending = store.OpsAskPending
	StateDecided = store.OpsAskDecided
	StateExpired = store.OpsAskExpired
)

// DefaultOptions are what an ask offers when it names none.
var DefaultOptions = []string{"approve", "deny"}

var (
	ErrNotFound      = errors.New("no such ask")
	ErrAlreadyClosed = errors.New("ask already decided")
	ErrBadOption     = errors.New("not one of the ask's options")
	ErrInvalid       = errors.New("invalid ask")
)

// Ask is one decision put to the operator.
type Ask struct {
	ID          string     `json:"id"`
	Code        string     `json:"code"`
	Kind        Kind       `json:"kind"`
	Title       string     `json:"title"`
	Body        string     `json:"body,omitempty"`
	Options     []string   `json:"options"`
	From        string     `json:"from,omitempty"`
	Ref         string     `json:"ref,omitempty"`
	Expires     time.Time  `json:"expires"`
	CallbackURL string     `json:"callback_url,omitempty"`
	State       string     `json:"state"`
	Decision    string     `json:"decision,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	DecidedBy   string     `json:"decided_by,omitempty"`
	DecidedVia  string     `json:"decided_via,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	RemindedAt  *time.Time `json:"reminded_at,omitempty"`
	DecidedAt   *time.Time `json:"decided_at,omitempty"`
	Deliveries  []Delivery `json:"deliveries,omitempty"`
	// CallbackToken is sent as a bearer token on the callback; never shown.
	CallbackToken string `json:"-"`
}

// Delivery is where an ask was posted.
type Delivery struct {
	Channel string `json:"channel"`
	To      string `json:"to,omitempty"`
	Thread  string `json:"thread,omitempty"`
	// MessageID is the platform's id for the posted ask, which a quoted reply
	// names; empty where the channel does not say.
	MessageID string `json:"message_id,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Sender posts to a KARMAX channel; *comms.Manager is one.
type Sender interface {
	PostThreadID(ctx context.Context, channelID, target, thread, content string) (threadID, messageID string, err error)
}

// Repo is where asks live; *store.Store is one.
type Repo interface {
	CreateOpsAsk(a store.OpsAsk) error
	GetOpsAsk(id string) (store.OpsAsk, error)
	GetOpsAskByCode(code string) (store.OpsAsk, error)
	ListOpsAsks(state string, limit int) ([]store.OpsAsk, error)
	ListOpsAsksAfter(state string, created time.Time, id string, limit int) ([]store.OpsAsk, error)
	SetOpsAskDeliveries(id, deliveriesJSON string) error
	ResolveOpsAsk(id, state, decision, reason, by, via string, at time.Time) (bool, error)
	MarkOpsAskReminded(id string, at time.Time) (bool, error)
}

// Config tunes the service. Zero values take the defaults noted.
type Config struct {
	// Targets are the operator's own chats; nothing else is ever sent an ask.
	Targets []Target
	// DefaultTTL is how long an ask with no expiry stays open (24h).
	DefaultTTL time.Duration
	// RemindAt is the fraction of an ask's life after which the one reminder
	// goes out (0.5); 1 or more sends none.
	RemindAt float64
	// Tick is how often expiry and reminders are checked (30s).
	Tick time.Duration
	// MaxWait caps a long poll (5m).
	MaxWait time.Duration
	// CallbackHosts are the hosts (host or host:port) a callback may reach
	// besides loopback.
	CallbackHosts []string
	Now           func() time.Time
	HTTP          *http.Client
}

// Service is the ask layer.
type Service struct {
	repo  Repo
	send  Sender
	cfg   Config
	log   *zap.Logger
	mu    sync.Mutex
	waits map[string]chan struct{}
	wg    sync.WaitGroup
}

// New builds the service.
func New(repo Repo, send Sender, cfg Config, log *zap.Logger) *Service {
	if cfg.DefaultTTL <= 0 {
		cfg.DefaultTTL = 24 * time.Hour
	}
	if cfg.RemindAt <= 0 {
		cfg.RemindAt = 0.5
	}
	if cfg.Tick <= 0 {
		cfg.Tick = 30 * time.Second
	}
	if cfg.MaxWait <= 0 {
		cfg.MaxWait = 5 * time.Minute
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 10 * time.Second}
	}
	// A callback goes where it was allowed to, never where a redirect points.
	hc := *cfg.HTTP
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cfg.HTTP = &hc
	if log == nil {
		log = zap.NewNop()
	}
	// The operator's own chats are replies, not proactive outbound.
	if r, ok := send.(interface{ RegisterOperatorTarget(string) }); ok {
		for _, t := range cfg.Targets {
			if t.To != "" {
				r.RegisterOperatorTarget(t.To)
			}
		}
	}
	return &Service{repo: repo, send: send, cfg: cfg, log: log, waits: map[string]chan struct{}{}}
}

// Targets reports the operator chats asks go to.
func (s *Service) Targets() []Target { return append([]Target(nil), s.cfg.Targets...) }

// Create stores an ask and posts it to every operator chat.
func (s *Service) Create(ctx context.Context, in Ask) (Ask, error) {
	now := s.cfg.Now()
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		return Ask{}, fmt.Errorf("%w: a title is required", ErrInvalid)
	}
	if in.Kind == "" {
		in.Kind = KindGeneric
	}
	switch in.Kind {
	case KindMerge, KindSpec, KindMilestone, KindSecret, KindGeneric:
	default:
		return Ask{}, fmt.Errorf("%w: kind %q is not merge, spec, milestone, secret or generic", ErrInvalid, in.Kind)
	}
	opts, err := cleanOptions(in.Options)
	if err != nil {
		return Ask{}, err
	}
	in.Options = opts
	if in.Expires.IsZero() {
		in.Expires = now.Add(s.cfg.DefaultTTL)
	}
	if !in.Expires.After(now) {
		return Ask{}, fmt.Errorf("%w: expires is in the past", ErrInvalid)
	}
	if in.CallbackURL != "" {
		u, err := url.Parse(in.CallbackURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Ask{}, fmt.Errorf("%w: callback_url must be an http(s) URL", ErrInvalid)
		}
		if !s.callbackAllowed(u) {
			return Ask{}, fmt.Errorf("%w: callback_url host %s is not allowed", ErrInvalid, u.Host)
		}
	}
	in.ID = uuid.New().String()
	in.State = StatePending
	in.CreatedAt = now
	in.Decision, in.Reason, in.DecidedBy, in.DecidedVia = "", "", "", ""
	in.RemindedAt, in.DecidedAt, in.Deliveries = nil, nil, nil

	for attempt := 0; ; attempt++ {
		in.Code = newCode()
		err := s.repo.CreateOpsAsk(toRow(in))
		if err == nil {
			break
		}
		if !errors.Is(err, store.ErrOpsAskCode) || attempt >= 10 {
			return Ask{}, fmt.Errorf("store ask: %w", err)
		}
	}

	text := askText(in, now)
	for _, t := range s.cfg.Targets {
		d := Delivery{Channel: t.Channel, To: t.To}
		thread, msgID, err := s.post(comms.WithSendKey(ctx, "opsask:"+in.ID), t.Channel, t.To, "", text)
		if err != nil {
			d.Error = err.Error()
			s.log.Warn("ask not delivered", zap.String("ask", in.Code), zap.String("channel", t.Channel), zap.Error(err))
		}
		d.Thread, d.MessageID = thread, msgID
		in.Deliveries = append(in.Deliveries, d)
	}
	b, _ := json.Marshal(in.Deliveries)
	if err := s.repo.SetOpsAskDeliveries(in.ID, string(b)); err != nil {
		s.log.Warn("ask deliveries not recorded", zap.String("ask", in.Code), zap.Error(err))
	}
	s.log.Info("ask posted", zap.String("ask", in.Code), zap.String("kind", string(in.Kind)),
		zap.String("from", in.From), zap.Int("channels", len(in.Deliveries)))
	return in, nil
}

// Get reads an ask by id or code.
func (s *Service) Get(idOrCode string) (Ask, error) {
	row, err := s.repo.GetOpsAsk(idOrCode)
	if errors.Is(err, sql.ErrNoRows) && isCode(idOrCode) {
		row, err = s.repo.GetOpsAskByCode(strings.ToUpper(idOrCode))
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Ask{}, ErrNotFound
	}
	if err != nil {
		return Ask{}, err
	}
	return fromRow(row), nil
}

// List lists asks newest first; an empty state lists every one.
func (s *Service) List(state string) ([]Ask, error) {
	rows, err := s.repo.ListOpsAsks(state, 200)
	if err != nil {
		return nil, err
	}
	out := make([]Ask, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

// Wait returns the ask once it is no longer pending, or after d at most.
func (s *Service) Wait(ctx context.Context, idOrCode string, d time.Duration) (Ask, error) {
	a, err := s.Get(idOrCode)
	if err != nil || a.State != StatePending || d <= 0 {
		return a, err
	}
	if d > s.cfg.MaxWait {
		d = s.cfg.MaxWait
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		ch := s.watch(a.ID)
		if a, err = s.Get(a.ID); err != nil || a.State != StatePending {
			return a, err
		}
		select {
		case <-ch:
		case <-timer.C:
			return s.Get(a.ID)
		case <-ctx.Done():
			return a, ctx.Err()
		}
	}
}

func (s *Service) watch(id string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch, ok := s.waits[id]
	if !ok {
		ch = make(chan struct{})
		s.waits[id] = ch
	}
	return ch
}

func (s *Service) wake(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ch, ok := s.waits[id]; ok {
		close(ch)
		delete(s.waits, id)
	}
}

// Decide records the operator's answer. The first answer wins; a later one
// gets ErrAlreadyClosed with the ask as it was decided. via names where the
// answer came from (a channel id, or "fleet" for the TUI).
func (s *Service) Decide(idOrCode, option, reason, by, via string) (Ask, error) {
	a, err := s.Get(idOrCode)
	if err != nil {
		return Ask{}, err
	}
	choice, ok := matchOption(a.Options, option)
	if !ok {
		return a, fmt.Errorf("%w: answer with %s", ErrBadOption, strings.Join(a.Options, " or "))
	}
	if a.State != StatePending {
		return a, ErrAlreadyClosed
	}
	if by == "" {
		by = "operator"
	}
	now := s.cfg.Now()
	if !now.Before(a.Expires) {
		s.expire(a, now)
		a, _ = s.Get(a.ID)
		return a, ErrAlreadyClosed
	}
	won, err := s.repo.ResolveOpsAsk(a.ID, StateDecided, choice, strings.TrimSpace(reason), by, via, now)
	if err != nil {
		return a, err
	}
	if a, err = s.Get(a.ID); err != nil {
		return a, err
	}
	if !won {
		if a.State == StatePending {
			// It ran out between the read and the write.
			s.expire(a, now)
			a, _ = s.Get(a.ID)
		}
		return a, ErrAlreadyClosed
	}
	s.log.Info("ask decided", zap.String("ask", a.Code), zap.String("decision", choice), zap.String("via", via))
	s.closed(a, decidedLine(a))
	return a, nil
}

// closed tells every channel and the requester that an ask is settled.
func (s *Service) closed(a Ask, line string) {
	s.wake(a.ID)
	s.broadcast(a, line)
	if a.CallbackURL != "" {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.callback(a)
		}()
	}
}

func (s *Service) broadcast(a Ask, line string) {
	for _, d := range a.Deliveries {
		if d.Error != "" {
			continue
		}
		// Each ask's messages are its own: the same words for two asks are
		// two messages, and a step repeated for one ask is a repeat.
		if _, _, err := s.post(comms.WithSendKey(context.Background(), "opsask:"+a.ID), d.Channel, d.To, d.Thread, line); err != nil {
			s.log.Warn("ask follow-up not delivered", zap.String("ask", a.Code), zap.String("channel", d.Channel), zap.Error(err))
		}
	}
}

// post sends as a notice: an ask is a fixed-frame report, so the near-duplicate
// guard must not take a similar title or the follow-up for a repeat.
func (s *Service) post(ctx context.Context, channelID, target, thread, text string) (string, string, error) {
	return s.send.PostThreadID(comms.WithProducer(ctx, comms.ProducerNotice), channelID, target, thread, text)
}

// callbackAllowed admits loopback and the configured hosts only, so an ask
// cannot make KARMAX post to an arbitrary address.
func (s *Service) callbackAllowed(u *url.URL) bool { return callbackAllowed(u, s.cfg.CallbackHosts) }

func callbackAllowed(u *url.URL, hosts []string) bool {
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" && (h == strings.ToLower(u.Host) || h == host) {
			return true
		}
	}
	return false
}

func (s *Service) callback(a Ask) {
	body, _ := json.Marshal(a)
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * time.Second)
		}
		req, err := http.NewRequest(http.MethodPost, a.CallbackURL, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if a.CallbackToken != "" {
			req.Header.Set("Authorization", "Bearer "+a.CallbackToken)
		}
		resp, err := s.cfg.HTTP.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode/100 == 2 {
				return
			}
			err = fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		s.log.Warn("ask callback failed", zap.String("ask", a.Code), zap.Int("attempt", attempt+1), zap.Error(err))
	}
}

// Run sends reminders and expires asks until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(s.cfg.Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Sweep()
		}
	}
}

// Sweep expires overdue asks and sends any reminder now due, over every
// pending ask, a page at a time.
func (s *Service) Sweep() {
	now := s.cfg.Now()
	var last store.OpsAsk
	for {
		rows, err := s.repo.ListOpsAsksAfter(StatePending, last.CreatedAt, last.ID, sweepPage)
		if err != nil {
			s.log.Warn("ask sweep failed", zap.Error(err))
			return
		}
		for _, r := range rows {
			s.sweepOne(fromRow(r), now)
		}
		if len(rows) < sweepPage {
			return
		}
		last = rows[len(rows)-1]
	}
}

const sweepPage = 200

func (s *Service) expire(a Ask, now time.Time) {
	won, err := s.repo.ResolveOpsAsk(a.ID, StateExpired, "", "", "", "", now)
	if err != nil || !won {
		return
	}
	if a, err = s.Get(a.ID); err == nil {
		s.closed(a, fmt.Sprintf("%s expired with no answer: %s", a.Code, a.Title))
	}
}

func (s *Service) sweepOne(a Ask, now time.Time) {
	if !now.Before(a.Expires) {
		s.expire(a, now)
		return
	}
	if a.RemindedAt != nil || s.cfg.RemindAt >= 1 {
		return
	}
	due := a.CreatedAt.Add(time.Duration(float64(a.Expires.Sub(a.CreatedAt)) * s.cfg.RemindAt))
	if now.Before(due) {
		return
	}
	if won, err := s.repo.MarkOpsAskReminded(a.ID, now); err == nil && won {
		s.broadcast(a, "Reminder: "+askText(a, now))
	}
}

// Close waits for callbacks in flight.
func (s *Service) Close() { s.wg.Wait() }

func askText(a Ask, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "KARMAX needs your decision · %s", a.Code)
	if a.Kind != KindGeneric {
		fmt.Fprintf(&b, " (%s)", a.Kind)
	}
	b.WriteString("\n" + a.Title)
	if a.Body != "" {
		b.WriteString("\n" + a.Body)
	}
	var meta []string
	if a.From != "" {
		meta = append(meta, "from "+a.From)
	}
	if a.Ref != "" {
		meta = append(meta, "ref "+a.Ref)
	}
	if len(meta) > 0 {
		b.WriteString("\n" + strings.Join(meta, " · "))
	}
	if isDefault(a.Options) {
		fmt.Fprintf(&b, "\nReply \"approve %s\" or \"deny %s <reason>\"", a.Code, a.Code)
	} else {
		fmt.Fprintf(&b, "\nReply \"%s <choice>\": %s", a.Code, strings.Join(a.Options, ", "))
	}
	fmt.Fprintf(&b, " · expires in %s", humanize(a.Expires.Sub(now)))
	return b.String()
}

func decidedLine(a Ask) string {
	line := fmt.Sprintf("%s %s by %s via %s: %s", a.Code, past(a.Decision), a.DecidedBy, a.DecidedVia, a.Title)
	if a.Reason != "" {
		line += " (" + a.Reason + ")"
	}
	return line
}

func past(option string) string {
	switch option {
	case "approve":
		return "approved"
	case "deny":
		return "denied"
	}
	return "decided " + option
}

func humanize(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d >= time.Minute:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return "under a minute"
}

func isDefault(opts []string) bool {
	return len(opts) == 2 && opts[0] == "approve" && opts[1] == "deny"
}

func cleanOptions(in []string) ([]string, error) {
	if len(in) == 0 {
		return append([]string(nil), DefaultOptions...), nil
	}
	seen := map[string]bool{}
	var out []string
	for _, o := range in {
		o = strings.ToLower(strings.TrimSpace(o))
		if o == "" || seen[o] {
			continue
		}
		if strings.ContainsAny(o, " \t\n") || isCode(o) {
			return nil, fmt.Errorf("%w: option %q must be one word", ErrInvalid, o)
		}
		seen[o] = true
		out = append(out, o)
	}
	if len(out) < 2 {
		return nil, fmt.Errorf("%w: an ask needs at least two options", ErrInvalid)
	}
	return out, nil
}

// codeAlphabet leaves out 0/O, 1/I/L, which read alike.
const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// newCode draws a four-character code with at least one letter and one digit,
// so a code is never an English word and never a bare number.
func newCode() string {
	for {
		b := make([]byte, 4)
		for i := range b {
			n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(codeAlphabet))))
			b[i] = codeAlphabet[n.Int64()]
		}
		if isCode(string(b)) {
			return string(b)
		}
	}
}

func isCode(s string) bool {
	if len(s) != 4 {
		return false
	}
	var letter, digit bool
	for _, r := range strings.ToUpper(s) {
		if !strings.ContainsRune(codeAlphabet, r) {
			return false
		}
		if r >= '0' && r <= '9' {
			digit = true
		} else {
			letter = true
		}
	}
	return letter && digit
}

func toRow(a Ask) store.OpsAsk {
	opts, _ := json.Marshal(a.Options)
	dels, _ := json.Marshal(a.Deliveries)
	return store.OpsAsk{
		ID: a.ID, Code: a.Code, Kind: string(a.Kind), Title: a.Title, Body: a.Body, OptionsJSON: string(opts),
		Requester: a.From, Ref: a.Ref, CallbackURL: a.CallbackURL, CallbackToken: a.CallbackToken,
		State: a.State, Decision: a.Decision, Reason: a.Reason, DecidedBy: a.DecidedBy, DecidedVia: a.DecidedVia,
		DeliveriesJSON: string(dels), CreatedAt: a.CreatedAt, ExpiresAt: a.Expires, RemindedAt: a.RemindedAt, DecidedAt: a.DecidedAt,
	}
}

func fromRow(r store.OpsAsk) Ask {
	a := Ask{
		ID: r.ID, Code: r.Code, Kind: Kind(r.Kind), Title: r.Title, Body: r.Body, From: r.Requester, Ref: r.Ref,
		CallbackURL: r.CallbackURL, CallbackToken: r.CallbackToken, State: r.State, Decision: r.Decision,
		Reason: r.Reason, DecidedBy: r.DecidedBy, DecidedVia: r.DecidedVia, CreatedAt: r.CreatedAt,
		Expires: r.ExpiresAt, RemindedAt: r.RemindedAt, DecidedAt: r.DecidedAt,
	}
	_ = json.Unmarshal([]byte(r.OptionsJSON), &a.Options)
	_ = json.Unmarshal([]byte(r.DeliveriesJSON), &a.Deliveries)
	return a
}
