package identity

import (
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"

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
}

// SenderFromEvent reads who sent a chat message or a source's item. ok is
// false for an event nobody sent.
func SenderFromEvent(evt bus.Event) (Sender, bool) {
	in, ok := comms.InboundFromEvent(evt)
	if !ok {
		return Sender{}, false
	}
	s := Sender{Channel: in.Channel, Account: in.Account, ID: in.From.ID, Name: in.From.Handle,
		Audience: in.Audience, IsBot: in.From.IsBot, Unverified: in.From.Unverified, Event: evt.ID}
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
	reGroupDigits       = regexp.MustCompile(`^\d+-\d+$|^\d{16,}$`)
)

// isWhatsAppGroup says whether an id is a group. Without its server, a group
// is still longer than any phone number (15 digits), or number-dash-time.
func isWhatsAppGroup(id string) bool {
	id = strings.ToLower(strings.TrimSpace(id))
	user, server, ok := strings.Cut(id, "@")
	if ok {
		return server == "g.us"
	}
	return reGroupDigits.MatchString(user)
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
		conversation = isWhatsAppGroup(h.ID)
		h.Account, h.ID = "", shown(h.ID)
	case chPhone:
		h.Account, h.ID = "", digits(h.ID)
	case chEmail:
		h.Account, h.ID = "", address(h.ID)
	case chGoogleChat:
		conversation = strings.HasPrefix(h.ID, "spaces/")
		h.Account = ""
		if strings.Contains(h.ID, "@") {
			h.ID = address(h.ID)
		}
	case chGitHub:
		h.Account, h.ID = "", strings.ToLower(strings.TrimPrefix(h.ID, "@"))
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
	return strings.ToLower(strings.TrimSpace(s))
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
func (s Sender) handle() (store.PersonHandle, bool) {
	if s.Unverified || strings.HasPrefix(strings.ToLower(s.Channel), "webhook:") && s.ID == s.Name {
		return store.PersonHandle{}, false
	}
	h, err := NewHandle(s.Channel, s.Account, s.ID)
	return h, err == nil
}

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
		if strings.Contains(s.ID, "@") {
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
		if person.Role != string(RoleOperator) {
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

func (w Who) operator() bool { return w.Known && w.Proven && w.Person.Role == string(RoleOperator) }

// Resolve finds the person behind a sender. What was linked by hand wins over
// the configured WhatsApp accounts, and those over the org directory.
func (p *People) Resolve(s Sender) (Who, error) {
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
		if ok {
			who.Person, who.Known, err = p.store.GetPerson(owner.PersonID)
			return who, err
		}
	}
	if h.Channel == chWhatsApp && p.dir.isOwnAccount(h.ID) {
		who.Known = true
		who.Person = store.Person{ID: "operator", Name: p.dir.Name(), Role: string(RoleOperator)}
		return who, nil
	}
	m, ok, err := p.store.MemberByExternal(strings.ToLower(s.Channel), strings.TrimSpace(s.ID))
	if err == nil && !ok {
		m, ok, err = p.store.MemberByExternal(h.Channel, h.ID)
	}
	if err != nil || !ok {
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
	return p.IsOperator(s)
}

// NoteDifference logs, in shadow, that the sender would have decided
// otherwise than the chat did. It logs no text, name, id or chat.
func (p *People) NoteDifference(s Sender, today bool) {
	if p.Mode() != ModeShadow {
		return
	}
	if would := p.IsOperator(s); would != today {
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
// has. The same name, or a handle once taken from somebody, is proposed for a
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
		if len(owners) == 1 && len(past) == 0 {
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
