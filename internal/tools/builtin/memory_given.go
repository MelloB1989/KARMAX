package builtin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// claudeSessions is the channel of what was said in a Claude session, as
// chatmemory.CaptureChannel.
const claudeSessions = "claude-code"

var errNotYourSource = errors.New("source_channel, source_chat and source_dir may be given only with the operator's own token: where a fact came from decides who may be told it")

// given is where a fact came from and the date it is about: the turn's, unless
// the call says otherwise. The source of a fact decides who is told it, so only
// a call with the operator's own token may give one; anybody else's is refused
// and not ignored, as the fact would be filed as something it is not.
func (t *MemoryIngestTool) given(ctx context.Context, input map[string]any) (src memory.Source, about memory.Date, err error) {
	str := func(k string) string { s, _ := input[k].(string); return strings.TrimSpace(s) }
	// What the turn was shown of memory it may be saving again.
	src = t.afterTurn(ctx)
	about.At = src.At
	day, occurred := str("date"), str("occurred_at")
	switch {
	case input["date"] != nil && day == "":
		return src, about, errors.New("date is not a date (YYYY-MM-DD) or an RFC 3339 time")
	case day != "" && occurred != "":
		return src, about, errors.New("give date or occurred_at, not both: they say the same thing")
	case day != "":
		if about, err = memory.ParseDate(day); err != nil {
			return src, about, fmt.Errorf("date: %w", err)
		}
	case occurred != "":
		at, ok := memory.ParseWhen(occurred, memory.OperatorLocation(), false)
		if !ok {
			return src, about, fmt.Errorf("occurred_at %q is not a date or RFC 3339 time", occurred)
		}
		about.At = at
	}

	if input["source_channel"] == nil && input["source_chat"] == nil && input["source_dir"] == nil {
		return src, about, nil
	}
	if !memory.OwnToken(ctx) {
		return src, about, errNotYourSource
	}
	channel, chat, dir := strings.ToLower(str("source_channel")), str("source_chat"), str("source_dir")
	switch {
	case channel == "":
		return src, about, errors.New("source_channel is needed to say where the fact came from")
	case memory.ReservedChannel(channel):
		return src, about, fmt.Errorf("source_channel %q is only for what is typed on the review page", channel)
	case dir != "" && channel != claudeSessions:
		return src, about, fmt.Errorf("source_dir is the directory of a Claude session: source_channel must be %q", claudeSessions)
	case dir != "" && !strings.HasPrefix(dir, "/"):
		return src, about, errors.New("source_dir must be an absolute path")
	}
	src = memory.ChatSource(channel, "", chat, "", "", about.At)
	if channel == claudeSessions {
		// The operator's own session, as its capture has it.
		src.Operator, src.Audience = true, memory.AudienceOperator
		if chat != "" {
			src.Conversation = channel + ":" + chat
		}
	} else {
		src.Writer = chat // who a direct chat is with; a group is nobody's login
	}
	src.Boundary, err = t.boundary(ctx, src, dir)
	return src, about, err
}

// afterTurn is the turn's own source after what the turn was shown. No event
// says whose company its chat is, and a note that a person opened to all of a
// company makes only the chats of others unsure, so that is looked up when it may
// matter. A company that cannot be read leaves the fact unsure.
func (t *MemoryIngestTool) afterTurn(ctx context.Context) memory.Source {
	own := memory.SourceFrom(ctx)
	src := own.AfterTurn(ctx)
	if !src.Unsure || own.Unsure || own.Boundary != "" {
		return src
	}
	placed := own
	var err error
	if placed.Boundary, err = t.boundary(ctx, own, ""); err != nil || placed.Boundary == "" {
		return src
	}
	src = placed.AfterTurn(ctx)
	src.Boundary = own.Boundary
	return src
}

// boundary is the company a chat or a session's directory belongs to, by the
// record of work, "" while that is off or nobody has said.
func (t *MemoryIngestTool) boundary(ctx context.Context, src memory.Source, dir string) (b string, err error) {
	mode := work.ModeFromEnv()
	if mode == work.Off || t.Store == nil || src.Chat == "" && dir == "" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	record := work.New(t.Store, work.Options{Mode: mode, Filter: safety.Mask, Log: zap.NewNop()})
	switch {
	case dir != "":
		b, err = record.SessionBoundary(ctx, dir, "")
	case src.Channel != claudeSessions:
		at := work.Arrival{Chats: []string{work.ChatKey(src.Conversation)}}
		if src.Account != "" {
			at.Accounts = []string{work.AccountKey(src.Channel, src.Account)}
		}
		b, err = record.Boundary(ctx, at)
	}
	if err != nil {
		return "", fmt.Errorf("whose the source is could not be read: %w", err)
	}
	if work.IsIsland(b) {
		b = "" // nobody has said whose it is
	}
	return b, nil
}
