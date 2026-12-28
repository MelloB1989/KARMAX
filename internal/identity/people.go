package identity

import (
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// People is the directory of everybody, on every channel. It answers "is this
// the operator?" from who sent a message, never from the chat it arrived in,
// and never from a name or from what the message says.

// Roles a person has, beside RoleOperator.
const (
	RoleColleague Role = "colleague"
	RoleOutsider  Role = "outsider"
	RoleBot       Role = "bot"
)

// ParseRole reads a person's role.
func ParseRole(s string) (Role, error) {
	switch r := Role(strings.ToLower(strings.TrimSpace(s))); r {
	case RoleOperator, RoleColleague, RoleOutsider, RoleBot:
		return r, nil
	}
	return "", fmt.Errorf("unknown role %q: use operator, colleague, outsider or bot", s)
}

// Mode is the KARMAX_PEOPLE switch.
type Mode string

const (
	ModeOff    Mode = ""       // the chat decides, as before
	ModeShadow Mode = "shadow" // the chat decides; differences are logged
	ModeOn     Mode = "on"     // the sender decides
)

// ParseMode reads KARMAX_PEOPLE.
func ParseMode(s string) (Mode, error) {
	switch v := strings.ToLower(strings.TrimSpace(s)); v {
	case "", "off":
		return ModeOff, nil
	case "shadow", "on":
		return Mode(v), nil
	}
	return ModeOff, fmt.Errorf("KARMAX_PEOPLE=%q: use shadow or on, or leave it unset", s)
}

// ErrNoOperator is why `on` refuses to start: nobody could ever be answered.
var ErrNoOperator = errors.New("KARMAX_PEOPLE=on, but no operator is set, so nobody could give KARMAX a command. " +
	"Set one with `karmax people set-operator <channel> <your id there>`, " +
	"or put your own WhatsApp number (not a group) in WHATSAPP_OPERATOR_CHATS")

// ErrNoWhatsAppID is why `on` refuses to start where the operator might be
// locked out of WhatsApp.
var ErrNoWhatsAppID = errors.New("KARMAX_PEOPLE=on, but KARMAX does not know the id your WhatsApp messages arrive under. " +
	"WhatsApp may send them under an internal id (...@lid) instead of your number, and then you would be locked out. " +
	"Start once with KARMAX_PEOPLE=shadow and WHATSAPP_WEBHOOK_SECRET set, send KARMAX a direct message, and switch on after that; " +
	"or set the id yourself: `karmax people set-operator whatsapp <id>@lid`. If the id you set is an internal one, it needs its @lid. Known so far")

// VouchKind is what a provider can vouch for.
type VouchKind string

const (
	VouchEmail VouchKind = "email"
	VouchPhone VouchKind = "phone"
)

// Vouch is an address or number the provider itself verified for the sender's
// account. A From header or a profile field anybody can type is not one.
type Vouch struct {
	Kind  VouchKind
	Value string
}

// Sender is who wrote a message and where: comms.Sender with its channel.
type Sender struct {
	Channel, Account string
	ID               string // the provider's id for them
	Name             string // what the provider shows; decides nothing
	Audience         comms.Audience
	IsBot            bool
	Unverified       bool // nothing vouches for ID: it is what the caller wrote
	Vouched          []Vouch
	Event            string // the event it arrived in, for the log
	Addressed        bool   // the message speaks to KARMAX
}

// SenderFromEvent reads who sent a chat message or a source's item. ok is
// false for an event nobody sent.
func SenderFromEvent(evt bus.Event) (Sender, bool) {
	in, ok := comms.InboundFromEvent(evt)
	if !ok {
		return Sender{}, false
	}
	s := Sender{Channel: in.Channel, Account: in.Account, ID: in.From.ID, Name: in.From.Handle,
		Audience: in.Audience, IsBot: in.From.IsBot, Unverified: in.From.Unverified, Event: evt.ID,
		Addressed: in.AddressedToUs}
	// WhatsApp's sender id has lost its server, which is what tells a phone
	// number from an internal id.
	if jid, _ := evt.Payload["sender_jid"].(string); jid != "" {
		s.ID = jid
	}
	return s, true
}

// The channels a handle is filed under. Several channels share one id space.
const (
	chWhatsApp   = "whatsapp"
	chSlack      = "slack"
	chGoogleChat = "gchat"
	chEmail      = "email"
	chPhone      = "phone"
	chGitHub     = "github"
)

func canonicalChannel(ch string) string {
	switch ch = strings.ToLower(strings.TrimSpace(ch)); ch {
	case "gmail", "gcal":
		return chEmail
	case "webhook:googlechat":
		return chGoogleChat
	}
	return ch
}

var (
	reSlackConversation = regexp.MustCompile(`^[CGD][A-Z0-9]{6,}$`)
	reGroupDigits       = regexp.MustCompile(`^[\d-]*\d[\d-]*$`)
)

// isWhatsAppGroup says whether an id is a group. Without its server, a group
// is still longer than any phone number (15 digits), or number-dash-time.
func isWhatsAppGroup(id string) bool {
	id = strings.ToLower(strings.TrimSpace(id))
	user, server, ok := strings.Cut(id, "@")
	if ok {
		return server == "g.us"
	}
	return reGroupDigits.MatchString(user) && len(digits(user)) > 15
}

// NewHandle files an id under its channel in the one form it is compared in.
// It refuses what no person can be: nothing at all, or a group or a chat.
func NewHandle(channel, account, id string) (store.PersonHandle, error) {
	h := store.PersonHandle{Channel: canonicalChannel(channel), Account: strings.TrimSpace(account), ID: strings.TrimSpace(id)}
	if h.Channel == "" || h.ID == "" {
		return h, errors.New("a handle needs a channel and an id")
	}
	conversation := false
	switch h.Channel {
	case chWhatsApp:
		h.ID = comms.PlainNumber(h.ID)
		conversation = isWhatsAppGroup(h.ID)
		h.Account, h.ID = "", shown(h.ID)
	case chPhone:
		h.Account, h.ID = "", digits(h.ID)
	case chEmail:
		h.Account, h.ID = "", address(h.ID)
	case chGoogleChat:
		conversation = strings.HasPrefix(h.ID, "spaces/")
		if strings.Contains(h.ID, "@") {
			h.ID = address(h.ID)
		}
	case chGitHub:
		h.Account, h.ID = "", lower(strings.TrimPrefix(h.ID, "@"))
	case chSlack:
		conversation = reSlackConversation.MatchString(h.ID)
	}
	if conversation {
		return h, fmt.Errorf("%s on %s is a conversation, not a person", h.ID, h.Channel)
	}
	if h.ID == "" {
		return h, fmt.Errorf("%q is not an id on %s", id, h.Channel)
	}
	return h, nil
}

func digits(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
}

func address(s string) string {
	if a, err := mail.ParseAddress(s); err == nil {
		s = a.Address
	}
	return lower(strings.TrimSpace(s))
}

// lower folds ASCII only: Unicode folding turns some look-alike letters, such
// as the Kelvin sign, into plain ones, and so one account into another.
func lower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// FromOperator is the one answer to "is this the operator?" for an event: from
// who sent it and how that was verified. byChat is the answer the chat gives,
// which counts only while KARMAX_PEOPLE leaves it to the chat. A sender nothing
// vouches for is never the operator, whatever the switch says; the app is
// theirs by definition; and any other event is nobody's message.
func FromOperator(evt bus.Event, byChat bool, p *People) bool {
	switch evt.Kind {
	case "api.chat":
		return true
	case bus.EventCommsMessage:
		from, _ := SenderFromEvent(evt)
		return !from.Unverified && p.FromOperator(from, byChat)
	}
	return false
}

// handle is the sender's own handle. A relay that was sent no user id reports
// the display name in its place, which anybody can choose: that is no handle.
// SentByOperator is FromOperator for whoever reads a chat rather than obeys
// it: with the switch on, what the operator says to others in a group is no
// command, and is theirs all the same.
func SentByOperator(evt bus.Event, byChat bool, p *People) bool {
	if evt.Kind != bus.EventCommsMessage || p.Mode() != ModeOn {
		return FromOperator(evt, byChat, p)
	}
	from, ok := SenderFromEvent(evt)
	return ok && !from.Unverified && p.IsOperator(from)
}

// ChannelKind is the id space a channel type's ids belong to.
func ChannelKind(channelType string) string { return canonicalChannel(channelType) }

func (s Sender) handle() (store.PersonHandle, bool) {
	if s.Unverified || s.posted() && s.ID == s.Name {
		return store.PersonHandle{}, false
	}
	h, err := NewHandle(s.Channel, s.Account, s.ID)
	if s.posted() && h.Channel == chGoogleChat && strings.Contains(h.ID, "@") {
		return h, false // Google Chat posts "users/<number>": only a forger writes an address
	}
	return h, err == nil
}

// posted reports a message that came through a webhook, whose token says which
// channel posted it, and nothing about the ids in it.
func (s Sender) posted() bool { return strings.HasPrefix(strings.ToLower(s.Channel), "webhook:") }

// vouches is what the provider verified: what the adapter passed, and what
// the id itself is. A WhatsApp account is its phone number; Google Chat gives
// the address of a signed-in account.
func (s Sender) vouches() []Vouch {
	out := append([]Vouch(nil), s.Vouched...)
	switch canonicalChannel(s.Channel) {
	case chWhatsApp:
		if strings.HasSuffix(strings.ToLower(s.ID), "@s.whatsapp.net") {
			out = append(out, Vouch{VouchPhone, Bare(s.ID)})
		}
	case chGoogleChat:
		if strings.Contains(s.ID, "@") && !s.posted() {
			out = append(out, Vouch{VouchEmail, s.ID})
		}
	}
	return out
}

func (s Sender) vouchedFor(addr string) bool {
	for _, v := range s.Vouched {
		if v.Kind == VouchEmail && address(v.Value) == addr {
			return true
		}
	}
	return false
}

// People is safe for concurrent use. A nil People changes nothing.
type People struct {
	mode  Mode
	dir   *Directory
	store *store.Store
	log   *zap.Logger
}

// NewPeople builds the directory. With ModeOn it returns ErrNoOperator when no
// operator is set.
func NewPeople(mode Mode, dir *Directory, s *store.Store, log *zap.Logger) (*People, error) {
	p := &People{mode: mode, dir: dir, store: s, log: log}
	if mode != ModeOn {
		return p, nil
	}
	set, err := p.operatorSet()
	if err != nil {
		return nil, fmt.Errorf("people: %w", err)
	}
	if !set {
		return nil, ErrNoOperator
	}
	return p, nil
}

// Mode is the switch's value; ModeOff for a nil People.
func (p *People) Mode() Mode {
	if p == nil {
		return ModeOff
	}
	return p.mode
}

// OperatorSet says whether any message could be the operator's now: the last one
// may have been taken out since NewPeople.
func (p *People) OperatorSet() (bool, error) { return p.operatorSet() }

// operatorSet says whether any message could be the operator's.
func (p *People) operatorSet() (bool, error) {
	for _, a := range p.dir.ownAccounts() {
		if who, err := p.Resolve(Sender{Channel: chWhatsApp, ID: a}); err != nil {
			return false, err
		} else if who.operator() {
			return true, nil
		}
	}
	all, err := p.store.ListPeople()
	if err != nil {
		return false, err
	}
	for _, person := range all {
		if person.Role != string(RoleOperator) || person.Gone(time.Now()) {
			continue
		}
		hs, err := p.store.PersonHandles(person.ID)
		if err != nil {
			return false, err
		}
		for _, h := range hs {
			if h.Channel != chEmail {
				return true, nil
			}
		}
	}
	return false, nil
}

// Who is the answer to "who sent this?".
type Who struct {
	Known  bool
	Person store.Person
	// Proven is false when the channel lets a sender write any id: an email's
	// From names somebody, and proves nothing.
	Proven bool
}

// asOf takes the role from somebody who has left: they are an outsider then.
func (w Who) asOf(now time.Time) Who {
	if w.Person.Gone(now) {
		w.Person.Role = string(RoleOutsider)
	}
	return w
}

func (w Who) operator() bool { return w.Known && w.Proven && w.Person.Role == string(RoleOperator) }

// Resolve finds the person behind a sender. What was linked by hand wins over
// the configured WhatsApp accounts, and those over the org directory.
func (p *People) Resolve(s Sender) (Who, error) {
	who, err := p.resolve(s)
	return who.asOf(time.Now()), err
}

func (p *People) resolve(s Sender) (Who, error) {
	h, ok := s.handle()
	if !ok {
		return Who{}, nil
	}
	who := Who{Proven: h.Channel != chEmail || s.vouchedFor(h.ID)}
	accounts := []string{h.Account}
	if h.Account != "" {
		accounts = append(accounts, "")
	}
	for _, account := range accounts {
		owner, ok, err := p.store.HandleOwner(h.Channel, account, h.ID)
		if err != nil {
			return Who{}, err
		}
		if ok && owner.ID == h.ID { // a database may compare without case or accents
			who.Person, who.Known, err = p.store.GetPerson(owner.PersonID)
			return who, err
		}
	}
	if h.Channel == chPhone {
		// A WhatsApp account is its number, so the number is whoever has it there.
		owner, ok, err := p.store.HandleOwner(chWhatsApp, "", shown(h.ID+"@s.whatsapp.net"))
		if err != nil {
			return Who{}, err
		}
		if ok {
			who.Person, who.Known, err = p.store.GetPerson(owner.PersonID)
			return who, err
		}
	}
	if h.Channel == chWhatsApp && p.dir.isOwnAccount(h.ID) ||
		h.Channel == chPhone && slices.Contains(p.dir.ownAccounts(), h.ID) { // never an "@lid", which is no number
		var err error
		who.Person, err = p.operator()
		who.Known = err == nil
		return who, err
	}
	if h.Channel == chWhatsApp && isLID(h.ID) {
		number, ok, err := p.store.KVGet(AliasGroup, h.ID)
		if err != nil {
			return Who{}, err
		}
		if ok && !isLID(number) {
			return p.resolve(Sender{Channel: chWhatsApp, ID: number + numberServer})
		}
	}
	m, ok, err := p.store.MemberByExternal(strings.ToLower(s.Channel), strings.TrimSpace(s.ID))
	if err == nil && !ok {
		m, ok, err = p.store.MemberByExternal(h.Channel, h.ID)
	}
	if err != nil || !ok || m.ExternalID != h.ID && m.ExternalID != strings.TrimSpace(s.ID) {
		return Who{}, err
	}
	who.Known = true
	person, ok, err := p.store.PersonByMember(m.Member)
	if err != nil {
		return Who{}, err
	}
	if ok {
		who.Person = person
		return who, nil
	}
	who.Person = store.Person{ID: "member:" + m.Member, Name: m.Name, Role: string(RoleColleague), Member: m.Member}
	if m.Org != "" {
		who.Person.Companies = []string{m.Org}
	}
	return who, nil
}

// operator is who the configured accounts belong to: the one person with that
// role, so that their other handles are the same person, else a stand-in.
func (p *People) operator() (store.Person, error) {
	who := store.Person{ID: "operator", Name: p.dir.Name(), Role: string(RoleOperator)}
	all, err := p.store.ListPeople()
	if err != nil {
		return store.Person{}, err
	}
	found := 0
	for _, person := range all {
		if person.Role == string(RoleOperator) && !person.Gone(time.Now()) {
			who = person
			found++
		}
	}
	if found > 1 {
		return store.Person{ID: "operator", Name: p.dir.Name(), Role: string(RoleOperator)}, nil
	}
	return who, nil
}

// IsOperator reports whether the operator sent it. An unknown sender, a bot, a
// group and an unproven address never are, and neither is anybody when the
// directory can't be read.
func (p *People) IsOperator(s Sender) bool {
	if p == nil || s.IsBot {
		return false
	}
	who, err := p.Resolve(s)
	if err != nil {
		p.log.Error("people: could not look the sender up, so they are not treated as the operator",
			zap.String("channel", s.Channel), zap.Error(err))
		return false
	}
	return who.operator()
}

// FromOperator is the answer to act on: today's, which the chat decides,
// unless the switch is on.
func (p *People) FromOperator(s Sender, today bool) bool {
	if p.Mode() != ModeOn {
		return today
	}
	return p.commands(s)
}

// commands reports a message as the operator's to KARMAX. What they say to
// others in a group is theirs too, but no command until it speaks to KARMAX.
func (p *People) commands(s Sender) bool {
	if (s.Audience == comms.AudienceGroup || s.Audience == comms.AudiencePublic) && !s.Addressed {
		return false
	}
	return p.IsOperator(s)
}

// NoteDifference logs, in shadow, that the sender would have decided
// otherwise than the chat did. It logs no text, name, id or chat.
func (p *People) NoteDifference(s Sender, today bool) {
	if p.Mode() != ModeShadow {
		return
	}
	if would := p.commands(s); would != today {
		p.log.Info("people: the sender decides otherwise than the chat",
			zap.String("event", s.Event), zap.String("channel", s.Channel), zap.String("audience", string(s.Audience)),
			zap.Bool("operator_by_chat", today), zap.Bool("operator_by_sender", would))
	}
}

// vouchChannels are the channels whose handles are such an address or number.
var vouchChannels = map[VouchKind][]string{
	VouchPhone: {chPhone, chWhatsApp},
	VouchEmail: {chEmail, chGoogleChat},
}

// Observe learns from a message by somebody not known yet. Their handle joins
// a person only when the provider vouches for an address or number that person
// has, and never in shadow, where it is proposed instead. The same name, or a handle once taken from somebody, is proposed for a
// person to confirm. A stranger is not stored.
func (p *People) Observe(s Sender) error {
	if p.Mode() == ModeOff || s.IsBot {
		return nil
	}
	h, ok := s.handle()
	if !ok {
		return nil
	}
	if who, err := p.Resolve(s); err != nil || who.Known {
		return err
	}
	owners := map[string]VouchKind{}
	for _, v := range s.vouches() {
		for _, ch := range vouchChannels[v.Kind] {
			at, err := NewHandle(ch, "", v.Value)
			if err != nil {
				continue
			}
			owner, ok, err := p.store.HandleOwner(at.Channel, at.Account, at.ID)
			if err != nil {
				return err
			}
			if ok {
				owners[owner.PersonID] = v.Kind
			}
		}
	}
	past, err := p.store.HandleHistory(h.Channel, h.Account, h.ID)
	if err != nil {
		return err
	}
	for id, kind := range owners {
		if len(owners) == 1 && len(past) == 0 && p.mode == ModeOn {
			h.PersonID, h.Verified = id, "provider:"+string(kind)
			return p.store.LinkHandle(h)
		}
		if err := p.propose(h, id, s.Name, "the provider vouches for the same "+string(kind)); err != nil {
			return err
		}
	}
	name := strings.TrimSpace(s.Name)
	if len(owners) > 0 || name == "" {
		return nil
	}
	all, err := p.store.ListPeople()
	if err != nil {
		return err
	}
	for _, person := range all {
		if strings.EqualFold(strings.TrimSpace(person.Name), name) {
			if err := p.propose(h, person.ID, s.Name, "the same name, which proves nothing"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *People) propose(h store.PersonHandle, person, name, why string) error {
	return p.store.ProposeHandle(store.PersonProposal{Channel: h.Channel, Account: h.Account, ID: h.ID,
		PersonID: person, Name: name, Reason: why})
}

// Entry is a person as the memory rules know them: the same fields, in the same
// order, as memory.Person, so that one converts to the other.
type Entry struct {
	ID, Name, Company string
	// Left is when they left, zero while they are here.
	Left time.Time
}

func entryOf(p store.Person) Entry {
	e := Entry{ID: p.ID, Name: p.Name}
	if len(p.Companies) == 1 { // of two, neither is theirs alone
		e.Company = p.Companies[0]
	}
	if p.Left != nil {
		e.Left = *p.Left
	}
	return e
}

// Who is the person a login belongs to; false for nobody known, and when the
// directory can't be read. It says whose the login is, not that a message
// claiming to come from it did. It does not depend on KARMAX_PEOPLE.
func (p *People) Who(channel, account, handle string) (Entry, bool) {
	if p == nil {
		return Entry{}, false
	}
	who, err := p.Resolve(Sender{Channel: channel, Account: account, ID: handle})
	if err != nil {
		p.log.Error("people: could not look a login up, so it is nobody's", zap.String("channel", channel), zap.Error(err))
		return Entry{}, false
	}
	return entryOf(who.Person), who.Known
}

// Named is everybody of a name, each their own person however alike.
func (p *People) Named(name string) []Entry {
	if name = strings.TrimSpace(name); p == nil || name == "" {
		return nil
	}
	all, err := p.store.ListPeople()
	if err != nil {
		p.log.Error("people: could not look a name up", zap.Error(err))
		return nil
	}
	var out []Entry
	for _, person := range all {
		if strings.EqualFold(strings.TrimSpace(person.Name), name) {
			out = append(out, entryOf(person))
		}
	}
	return out
}

// isOwnAccount is IsOperator without the groups an install may list among the
// operator's chats: a group is never the operator.
func (d *Directory) isOwnAccount(id string) bool {
	if !d.IsOperator(id) {
		return false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return !d.groups[Bare(id)]
}

// ownAccounts are the operator's accounts, groups left out.
func (d *Directory) ownAccounts() []string {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	var out []string
	for _, a := range d.opShown {
		if !d.groups[Bare(a)] {
			out = append(out, a)
		}
	}
	return out
}
