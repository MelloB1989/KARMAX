// Package webhookchat is a chat channel for any platform that speaks incoming
// and outgoing webhooks — Google Chat, Slack, Discord, Microsoft Teams,
// Mattermost, Rocket.Chat, or a bespoke bridge. Adding a chat to KARMAX is a
// few lines of karmax.yaml rather than a new package:
//
//	comms:
//	  channels:
//	    - id: gchat
//	      type: webhook
//	      settings:
//	        preset: googlechat
//	        url: https://chat.googleapis.com/v1/spaces/AAA/messages?key=…&token=…
//	        url.spaces/BBB: https://chat.googleapis.com/v1/spaces/BBB/messages?…
//	        inbound_token: s3cret
//
// Outbound posts go only to addresses in these settings: the one the target
// names ("url.<target>"), else the default "url". An address written as the
// target is refused unless it is one of them. They must be https; http is
// accepted to localhost, and a private address with allow_private: "true". Inbound messages arrive
// on POST /comms/<id> (or settings.inbound_path) and are understood in the
// preset's shape, or as plain {"text","user","channel","thread"} JSON.
package webhookchat

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"go.uber.org/zap"
)

// Presets name the JSON shapes platforms expect.
const (
	PresetGeneric    = "generic"
	PresetGoogleChat = "googlechat"
	PresetSlack      = "slack"
	PresetDiscord    = "discord"
	PresetTeams      = "teams"
	PresetMattermost = "mattermost"
)

// Channel is one webhook-backed chat.
type Channel struct {
	id       string
	preset   string
	settings map[string]string
	dests    map[string]destination // where it may post, by id
	mu       sync.Mutex
	heard    map[string]bool // chats that wrote here since the start
	token    string
	// queryToken lets a post carry the token in its address (?token=), which
	// proxies and access logs keep. Off, KARMAX_COMMS_REQUIRE_TOKEN=1 refuses
	// such a post; without that switch it is accepted, with a warning.
	queryToken bool
	http       *http.Client
	in         chan comms.Message
	log        *zap.Logger
}

// New builds a channel from its karmax.yaml settings.
func New(id string, settings map[string]string, log *zap.Logger) *Channel {
	if settings == nil {
		settings = map[string]string{}
	}
	preset := strings.ToLower(strings.TrimSpace(settings["preset"]))
	if preset == "" {
		preset = PresetGeneric
	}
	return &Channel{
		id: id, preset: preset, settings: settings, dests: destinations(settings),
		token:      settings["inbound_token"],
		queryToken: settings["allow_query_token"] == "true",
		http:       newClient(settings["allow_private"] == "true"),
		in:         make(chan comms.Message, 64),
		log:        log,
	}
}

func (c *Channel) ID() string   { return c.id }
func (c *Channel) Type() string { return "webhook:" + c.preset }
func (c *Channel) Start(ctx context.Context) error {
	for _, w := range c.addressWarnings() {
		c.log.Error("webhook channel has an address that can't be used", zap.String("channel", c.id), zap.String("why", w))
	}
	if c.token == "" {
		if requireToken() {
			c.log.Error("webhook channel has no inbound_token, so it refuses every post; set one",
				zap.String("channel", c.id))
		} else {
			c.log.Error("webhook channel has no inbound_token: anyone who finds its address can post as anyone; set one",
				zap.String("channel", c.id))
		}
	}
	return nil
}

// Warnings names what is set up unsafely, or can't be used.
func (c *Channel) Warnings() []string { return append(c.tokenWarnings(), c.addressWarnings()...) }

// addressWarnings names the addresses that are not posted to, never what they are.
func (c *Channel) addressWarnings() []string {
	var out []string
	for id, d := range c.dests {
		if d.bad != nil {
			out = append(out, fmt.Sprintf("%s: nothing is sent there: %v", settingOf(id), d.bad))
		}
	}
	sort.Strings(out)
	return out
}

// tokenWarnings names a missing inbound token: without one, anyone who finds
// the address can post as anyone.
func (c *Channel) tokenWarnings() []string {
	if c.token != "" {
		if c.queryToken {
			return []string{"allow_query_token: the inbound token may travel in the address, where proxies and logs keep it"}
		}
		return nil
	}
	if requireToken() {
		return []string{"no inbound_token: every post is refused; set one"}
	}
	return []string{"no inbound_token: anyone who finds its address can post as anyone; set one (KARMAX_COMMS_REQUIRE_TOKEN=1 then refuses such posts)"}
}

// authorised reports whether a post carries the channel's token, compared in
// constant time: in a header, or in the address where that is allowed.
func (c *Channel) authorised(r *http.Request) bool {
	if sameToken(r.Header.Get("X-Karmax-Token"), c.token) ||
		sameToken(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), c.token) {
		return true
	}
	if !sameToken(r.URL.Query().Get("token"), c.token) {
		return false
	}
	if c.queryToken {
		return true
	}
	if requireToken() {
		c.log.Warn("refused a post with the inbound token in its address; send it in a header, or set allow_query_token",
			zap.String("channel", c.id))
		return false
	}
	c.log.Warn("a post carried the inbound token in its address, where proxies and logs keep it; send it in a header",
		zap.String("channel", c.id))
	return true
}

// sameToken compares a presented token with the channel's in constant time.
func sameToken(got, want string) bool {
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// requireToken reports whether a channel without an inbound token refuses
// posts (KARMAX_COMMS_REQUIRE_TOKEN=1). Off, such a channel accepts them as
// before and warns.
func requireToken() bool       { return comms.RequireToken() }
func (c *Channel) Stop() error { return nil }

func (c *Channel) IncomingMessages() <-chan comms.Message { return c.in }

// InboundPath is where this channel's inbound handler is mounted.
func (c *Channel) InboundPath() string {
	if p := c.settings["inbound_path"]; p != "" {
		return p
	}
	return "/comms/" + c.id
}

// Configured reports whether the channel can send anywhere at all.
func (c *Channel) Configured() bool {
	if c.settings["url"] != "" {
		return true
	}
	for k := range c.settings {
		if strings.HasPrefix(k, "url.") {
			return true
		}
	}
	return false
}

func (c *Channel) Send(ctx context.Context, target, content string) error {
	space, thread := splitThread(target)
	_, err := c.post(ctx, space, thread, content)
	return err
}

// splitThread reads a target that names a Google Chat thread
// (spaces/…/threads/…), as the asker's message reported it, as its space and
// that thread: a reply then lands in the asker's thread. Any other target is
// a space, posted to as before.
func splitThread(target string) (space, thread string) {
	if !isThreadName(target) {
		return target, ""
	}
	return target[:strings.Index(target, "/threads/")], target
}

// PostThread keeps a case in one thread where the platform can (Google Chat
// threadKey, generic "thread"); elsewhere it posts plainly and returns no
// thread id.
func (c *Channel) PostThread(ctx context.Context, target, thread, text string) (string, error) {
	if thread == "" && c.preset == PresetGeneric {
		// The generic payload carries the key, so a bridge can group by it and
		// send it back as "thread" on a reply.
		thread = newKey()
	}
	id, err := c.post(ctx, target, thread, text)
	if err == nil && c.preset == PresetGeneric {
		id = thread
	}
	return id, err
}

func (c *Channel) post(ctx context.Context, target, thread, content string) (string, error) {
	u, err := c.urlFor(target)
	if err != nil {
		return "", comms.NotSent(err)
	}
	body, threadID, to := c.render(u.String(), target, thread, content)
	for i, chunk := range body {
		// Once a part has been posted, whatever fails after it leaves a
		// message that must not be sent whole again.
		failed := func(err error) (string, error) {
			if i > 0 {
				err = comms.PartlySent(err)
			}
			return "", err
		}
		b, _ := json.Marshal(chunk)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, bytes.NewReader(b))
		if err != nil {
			return failed(comms.NotSent(withoutURL(err)))
		}
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
		resp, err := c.http.Do(req)
		if errors.Is(err, errAddress) {
			return failed(fmt.Errorf("%s: the webhook address was %w: %w", c.id, withoutURL(err), comms.ErrRejected))
		}
		if err != nil {
			// The request may have reached the platform before the
			// connection failed: whether it posted is unknown.
			return failed(fmt.Errorf("%s: %w: %w", c.id, comms.ErrUnknownOutcome, withoutURL(err)))
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return failed(sendError(c.id, resp, []byte(scrub(string(raw), req.URL))))
		}
	}
	if fallback, reply := c.FallsBack(target); fallback && !reply {
		c.log.Warn("a target is not configured, so the message went to the default chat",
			zap.String("channel", c.id), zap.String("target", target))
	}
	return threadID, nil
}

// sendError is a refused post as a typed error: rate limited, with the wait
// the platform asked for; rejected for good (4xx); or of unknown outcome
// (5xx), since the platform may have posted it before failing.
func sendError(channel string, resp *http.Response, raw []byte) error {
	why := fmt.Sprintf("%s: webhook answered HTTP %d: %s", channel, resp.StatusCode, strings.TrimSpace(string(raw)))
	switch {
	case resp.StatusCode/100 == 3:
		// Some platforms take the post and then redirect, so it may be there.
		why = fmt.Sprintf("%s: webhook answered HTTP %d, a redirect KARMAX does not follow", channel, resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests:
		after := time.Minute
		if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s > 0 {
			after = time.Duration(s) * time.Second
		}
		return fmt.Errorf("%s: %w", why, comms.ErrRateLimited{After: after})
	case resp.StatusCode/100 == 4 && (comms.RefusedStatus(resp.StatusCode) || !comms.SendOnce()):
		return fmt.Errorf("%s: %w", why, comms.ErrRejected)
	}
	return fmt.Errorf("%s: %w", why, comms.ErrUnknownOutcome)
}

// attachmentNames names the files a Google Chat message carries.
func attachmentNames(gm map[string]any) []string {
	list, _ := gm["attachment"].([]any)
	var names []string
	for _, a := range list {
		if m, ok := a.(map[string]any); ok {
			names = append(names, first(s(m, "contentName"), "a file"))
		}
	}
	return names
}

// isThreadName reports whether a thread is a Google Chat thread's resource
// name (spaces/…/threads/…), as an inbound message reports it, rather than a
// key KARMAX chose.
func isThreadName(thread string) bool {
	return strings.HasPrefix(thread, "spaces/") && strings.Contains(thread, "/threads/")
}

// render shapes a message for the preset. It may split a long message (Discord
// caps at 2000 characters) and may add a thread parameter to the URL.
func (c *Channel) render(u, target, thread, content string) ([]map[string]any, string, string) {
	switch c.preset {
	case PresetGoogleChat:
		if isThreadName(thread) {
			// A thread a person started has a name and no key: a reply names
			// it, or it would open a new thread under that name as a key.
			u = withQuery(u, map[string]string{"messageReplyOption": "REPLY_MESSAGE_FALLBACK_TO_NEW_THREAD"})
			return []map[string]any{{"text": content, "thread": map[string]any{"name": thread}}}, thread, u
		}
		key := thread
		if key == "" {
			key = newKey()
		}
		u = withQuery(u, map[string]string{"threadKey": key, "messageReplyOption": "REPLY_MESSAGE_FALLBACK_TO_NEW_THREAD"})
		return []map[string]any{{"text": content}}, key, u
	case PresetDiscord:
		var out []map[string]any
		for _, part := range split(content, 1900) {
			out = append(out, map[string]any{"content": part})
		}
		return out, "", u
	case PresetSlack, PresetMattermost:
		m := map[string]any{"text": content}
		if thread != "" {
			m["thread_ts"] = thread
		}
		return []map[string]any{m}, "", u
	case PresetTeams:
		return []map[string]any{{"text": strings.ReplaceAll(content, "\n", "  \n")}}, "", u
	}
	m := map[string]any{"text": content, "channel": c.id}
	if target != "" && !looksLikeAddress(target) {
		m["target"] = target
	}
	if thread != "" {
		m["thread"] = thread
	}
	return []map[string]any{m}, "", u
}

func (c *Channel) SendEmbed(ctx context.Context, target string, e comms.Embed) error {
	var b strings.Builder
	if e.Title != "" {
		b.WriteString("*" + e.Title + "*\n")
	}
	if e.Description != "" {
		b.WriteString(e.Description + "\n")
	}
	for _, f := range e.Fields {
		fmt.Fprintf(&b, "• %s: %s\n", f.Name, f.Value)
	}
	if e.Footer != "" {
		b.WriteString("_" + e.Footer + "_")
	}
	return c.Send(ctx, target, strings.TrimSpace(b.String()))
}

// SendFile tells the chat a file could not be sent, and reports the file
// as not sent: an incoming webhook takes text only, so a file sent here must
// never be recorded as delivered.
func (c *Channel) SendFile(ctx context.Context, target, filename string, data []byte) error {
	notice := fmt.Sprintf("📎 %s (%d bytes) — files are not supported on this channel", filename, len(data))
	if err := c.Send(ctx, target, notice); err != nil {
		return err
	}
	return fmt.Errorf("%s: %s not sent: files are not supported on this channel: %w", c.id, filename, comms.ErrRejected)
}

// HandleInbound is the HTTP handler for messages arriving from the platform.
func (c *Channel) HandleInbound(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if c.token == "" && requireToken() {
		http.Error(w, "no inbound_token is configured for this channel", http.StatusUnauthorized)
		return
	}
	if c.token != "" && !c.authorised(r) {
		http.Error(w, "unauthorised", http.StatusUnauthorized)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	msg, ok, reason := c.parse(raw, r.Header.Get("Content-Type"))
	w.Header().Set("Content-Type", "application/json")
	if !ok {
		// Platform pings (Google Chat ADDED_TO_SPACE, Slack url_verification) are not messages.
		if ch := challenge(raw); ch != "" {
			_ = json.NewEncoder(w).Encode(map[string]string{"challenge": ch})
			return
		}
		if reason != "" {
			// A post that should have been a message but was not usable must
			// say so; a 200 would look delivered.
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
			return
		}
		_, _ = w.Write([]byte(`{}`))
		return
	}
	// Nothing vouches for the sender of a post to a channel with no token.
	msg.SenderUnverified, msg.SenderVerified = c.token == "", c.token != ""
	c.hear(msg.ChannelID)
	var handled chan error
	if comms.DurableAck() {
		handled = make(chan error, 1)
		msg.Done = func(err error) { handled <- err }
	}
	select {
	case c.in <- msg:
	default:
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	if handled != nil {
		// Answered only once the message is stored and published, so the
		// platform delivers again whatever KARMAX did not keep.
		select {
		case err := <-handled:
			if err != nil {
				http.Error(w, "not stored, try again", http.StatusServiceUnavailable)
				return
			}
		case <-time.After(durableAckWait):
			http.Error(w, "not stored yet, try again", http.StatusServiceUnavailable)
			return
		case <-r.Context().Done():
			return
		}
	}
	_, _ = w.Write([]byte(`{}`))
}

// durableAckWait is how long a post waits to be stored and published before
// the platform is asked to deliver it again; under the usual 10 s timeouts.
var durableAckWait = 8 * time.Second

// parse understands one inbound post. When it is not a message, reason is
// empty for a deliberate non-message (a platform event, a bot's own echo) and
// otherwise says why the post was unusable.
func (c *Channel) parse(raw []byte, contentType string) (msg comms.Message, ok bool, reason string) {
	msg = comms.Message{ChannelType: c.Type(), Direction: comms.Inbound, Timestamp: time.Now(), Metadata: map[string]any{}}
	const noMessage = `no message: send {"text": "..."} as JSON, or a form-encoded text field`
	var m map[string]any
	jsonErr := json.Unmarshal(raw, &m)
	// Slack/Mattermost outgoing webhooks are form-encoded. curl -d sends that
	// content type even with a JSON body, so a body that is a JSON object wins.
	if strings.HasPrefix(contentType, "application/x-www-form-urlencoded") && (jsonErr != nil || m == nil) {
		v, err := url.ParseQuery(string(raw))
		if err != nil || v.Get("text") == "" {
			return msg, false, noMessage
		}
		msg.Content, msg.SenderName, msg.SenderID = v.Get("text"), v.Get("user_name"), v.Get("user_id")
		msg.ChannelID = first(v.Get("channel_name"), v.Get("channel_id"))
		msg.ReplyToID = first(v.Get("thread"), v.Get("thread_ts"))
		msg.ThreadID = msg.ReplyToID
		msg.ID = first(v.Get("post_id"), v.Get("timestamp"), newKey())
		return msg, true, ""
	}
	if jsonErr != nil || m == nil {
		return msg, false, "body is not a JSON object"
	}
	// Google Chat app event.
	if gm, isGC := m["message"].(map[string]any); isGC {
		if t := s(m, "type"); t != "" && t != "MESSAGE" {
			return msg, false, ""
		}
		sender, _ := gm["sender"].(map[string]any)
		space, _ := gm["space"].(map[string]any)
		if space == nil {
			space, _ = m["space"].(map[string]any)
		}
		thread, _ := gm["thread"].(map[string]any)
		msg.Content = strings.TrimSpace(first(s(gm, "argumentText"), s(gm, "text")))
		if files := attachmentNames(gm); len(files) > 0 {
			// A file sent alone still reaches the agent, named.
			note := "[shared " + strings.Join(files, ", ") + "]"
			if msg.Content == "" {
				msg.Content = note
			} else {
				msg.Content += "\n" + note
			}
		}
		msg.SenderName, msg.SenderID = s(sender, "displayName"), s(sender, "name")
		msg.ChannelID = s(space, "name")
		msg.Metadata["is_group"] = !isDirectMessage(space)
		msg.Audience = spaceAudience(space)
		// A direct message, or an app event naming KARMAX (argumentText is
		// the text after the mention), speaks to KARMAX.
		_, mentioned := gm["argumentText"].(string)
		msg.AddressedToUs = msg.Audience == comms.AudienceDM || mentioned
		msg.ReplyToID = s(thread, "name")
		msg.ThreadID = msg.ReplyToID
		if k := s(thread, "threadKey"); k != "" {
			msg.Metadata["thread_key"] = k
		}
		msg.ID = first(s(gm, "name"), newKey())
		if s(sender, "type") == "BOT" {
			return msg, false, ""
		}
		if msg.Content == "" {
			return msg, false, noMessage
		}
		return msg, true, ""
	}
	// A platform event that is not a message (Google Chat ADDED_TO_SPACE).
	if t := s(m, "type"); t != "" && t != "MESSAGE" && m["text"] == nil && m["content"] == nil {
		return msg, false, ""
	}
	// Generic, and Slack/Discord-shaped JSON relays.
	msg.Content = strings.TrimSpace(first(s(m, "text"), s(m, "content"), s(m, "message")))
	msg.SenderName = first(s(m, "user"), s(m, "user_name"), s(m, "sender"), s(m, "username"), s(m, "author"))
	msg.SenderID = first(s(m, "user_id"), s(m, "sender_id"), msg.SenderName)
	msg.ChannelID = first(s(m, "channel"), s(m, "target"), s(m, "space"), s(m, "channel_id"))
	msg.ReplyToID = first(s(m, "thread"), s(m, "thread_ts"))
	msg.ThreadID = msg.ReplyToID
	msg.ID = first(s(m, "id"), s(m, "message_id"), newKey())
	if b, _ := m["bot"].(bool); b {
		return msg, false, ""
	}
	if msg.Content == "" {
		return msg, false, noMessage
	}
	return msg, true, ""
}

func challenge(raw []byte) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	return s(m, "challenge")
}

// isDirectMessage reports whether a Google Chat space is a one-to-one DM; a
// space that does not say is taken as a group.
func isDirectMessage(space map[string]any) bool {
	if dm, _ := space["singleUserBotDm"].(bool); dm {
		return true
	}
	return s(space, "spaceType") == "DIRECT_MESSAGE" || s(space, "type") == "DM"
}

// spaceAudience is who can read a Google Chat space, from what the space says
// about itself; a space that says nothing is unknown, never a DM.
func spaceAudience(space map[string]any) comms.Audience {
	if isDirectMessage(space) {
		return comms.AudienceDM
	}
	switch first(s(space, "spaceType"), s(space, "type")) {
	case "SPACE", "GROUP_CHAT", "ROOM":
		return comms.AudienceGroup
	}
	return comms.AudienceUnknown
}

func s(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

func first(v ...string) string {
	for _, x := range v {
		if x != "" {
			return x
		}
	}
	return ""
}

func newKey() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func withQuery(u string, add map[string]string) string {
	p, err := url.Parse(u)
	if err != nil {
		return u
	}
	q := p.Query()
	for k, v := range add {
		q.Set(k, v)
	}
	p.RawQuery = q.Encode()
	return p.String()
}

func split(s string, n int) []string {
	r := []rune(s)
	if len(r) <= n {
		return []string{s}
	}
	var out []string
	for len(r) > n {
		cut := n
		for i := n; i > n/2; i-- {
			if r[i] == '\n' {
				cut = i
				break
			}
		}
		out = append(out, string(r[:cut]))
		r = r[cut:]
	}
	return append(out, string(r))
}

// ChatScopedIDs: a post's id is whatever its sender gives it (a Slack or
// Mattermost timestamp, a relay's own number), which nothing makes unique
// across chats. Google Chat's names its space (comms.ChatScopedIDs).
func (c *Channel) ChatScopedIDs() bool { return c.preset != PresetGoogleChat }
