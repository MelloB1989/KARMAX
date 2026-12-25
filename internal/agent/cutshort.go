package agent

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// A question whose turn was cut after something was said on the way to its
// answer, and is not run again: the one who asked is told so, once. When the
// turn answered for a matter's owner, today's route takes the question up
// instead (workclaim's CutShort).
//
// Each is a row, written before the turn is closed and marked told before the
// word goes: however often the process is killed, it is said at most once.

const (
	cutGroup = "turn-cut-short"
	// saidGroup names the turns whose model had finished: what they said by
	// then was their answer, however it was sent.
	saidGroup = "turn-said-all"
	cutKept   = 7 * 24 * time.Hour

	cutShortLine = "I was cut off by a restart before I finished this. Ask me again for whatever is still missing."
)

// CutShort is a question left so.
type CutShort struct {
	Agent   string   `json:"agent"`
	Channel string   `json:"channel,omitempty"`
	Chat    string   `json:"chat,omitempty"`
	Answers string   `json:"answers,omitempty"` // the event it answered as its owner
	Turns   []string `json:"turns,omitempty"`   // as comms.Answering.Turn names them
	Told    bool     `json:"told,omitempty"`
	Claim   string   `json:"Claim"` // what store.KVReplaceIf goes by; another once told
}

// saidAll notes that the turn's model has finished.
func (a *Agent) saidAll(evt bus.Event, events []bus.Event) {
	if a.store == nil {
		return
	}
	for _, id := range append([]string{evt.ID}, eventIDs(events)...) {
		if id == "" {
			continue
		}
		if err := a.store.KVSet(saidGroup, id, "1", cutKept); err != nil {
			a.log.Warn("could not note that a turn had finished", zap.String("event", id), zap.Error(err))
		}
	}
}

// LeftShort writes down who is still owed a word for a cut turn that spoke,
// one row for a chat or an owned question. Not for a turn that had finished,
// or of which that cannot be told.
func LeftShort(st *store.Store, agentID string, events []bus.Event) error {
	var turns []string
	for _, e := range events {
		if _, said, err := st.KVGet(saidGroup, e.ID); err != nil || said {
			return err
		}
		turns = append(turns, "turn:"+e.ID)
	}
	done := map[string]bool{}
	for _, e := range events {
		c := CutShort{Agent: agentID, Turns: turns, Claim: uuid.New().String()}
		if c.Answers, _ = e.Payload[WorkAnswersKey].(string); c.Answers == "" {
			if c.Channel, _ = e.Payload["karmax_channel_id"].(string); e.Kind != bus.EventCommsMessage || c.Channel == "" {
				continue
			}
			c.Chat = chatOf(e)
		}
		if at := c.Answers + "\x00" + c.Channel + "\x00" + c.Chat; done[at] {
			continue
		} else {
			done[at] = true
		}
		raw, err := json.Marshal(c)
		if err != nil {
			return err
		}
		if _, _, err := st.KVClaim(cutGroup, e.ID, string(raw), cutKept); err != nil {
			return err
		}
	}
	return nil
}

// TellCutShort says what is owed. A word that surely did not go (its channel
// is not up yet) is tried again at the next call. takeUp gives an owner's
// question to today's route.
func TellCutShort(st *store.Store, find func(string) (*Agent, bool), takeUp func(event string, turns []string) error, log *zap.Logger) {
	rows, err := st.KVList(cutGroup)
	if err != nil {
		log.Warn("could not read which questions were cut off", zap.Error(err))
		return
	}
	for _, kv := range rows {
		var c CutShort
		if json.Unmarshal([]byte(kv.Value), &c) != nil || c.Told {
			continue
		}
		after := c
		after.Told, after.Claim = true, uuid.New().String()
		told, _ := json.Marshal(after)
		if c.Answers != "" {
			if err := takeUp(c.Answers, c.Turns); err != nil {
				log.Warn("could not have a cut owner's question taken up; it is tried again", zap.String("event", c.Answers), zap.Error(err))
			} else if _, err := st.KVReplaceIf(cutGroup, kv.Key, c.Claim, string(told), cutKept); err != nil {
				log.Warn("could not note a cut owner's question as taken up", zap.String("event", c.Answers), zap.Error(err))
			}
			continue
		}
		a, ok := find(c.Agent)
		if !ok || a.commsSend == nil && a.statusSend == nil {
			continue
		}
		if mine, err := st.KVReplaceIf(cutGroup, kv.Key, c.Claim, string(told), cutKept); err != nil || !mine {
			continue
		}
		if err := a.sendStatus(c.Channel, c.Chat, cutShortLine); err != nil {
			log.Warn("could not tell that a question was cut off", zap.String("event", kv.Key), zap.Error(err))
			if comms.DidNotSend(err) {
				_, _ = st.KVReplaceIf(cutGroup, kv.Key, after.Claim, kv.Value, cutKept)
			}
		}
	}
}

// leftShort is LeftShort for a turn a restart found cut: only when its chat,
// or the one its owner answered, heard from it, and no answer of its own went
// or may have gone.
func (l *lanes) leftShort(b *turnBatch) {
	heard, chats := false, map[string]bool{}
	var events []bus.Event
	for _, w := range b.events {
		events = append(events, w.evt)
		chats[chatOf(w.evt)] = true
		if k, _ := w.evt.Payload[WorkAnswersKey].(string); k != "" {
			heard = true // whether its owner spoke is in the question's own row
		}
	}
	for _, s := range b.sends {
		if s.Status == store.SendFailed {
			continue
		}
		if s.Final {
			return
		}
		heard = heard || s.Chat != "" && chats[s.Chat]
	}
	if b.owned || !heard && !b.spoke {
		return
	}
	if err := LeftShort(l.a.store, l.a.def.ID, events); err != nil {
		l.log.Warn("could not note a question that was cut off", zap.String("turn", b.id), zap.Error(err))
	}
}

// cutOwner has the question of an owner whose turn failed taken up, when all
// it said was on the way.
func (a *Agent) cutOwner(evt bus.Event, events []bus.Event) {
	if len(events) == 0 {
		events = []bus.Event{evt}
	}
	events = slices.DeleteFunc(slices.Clone(events), func(e bus.Event) bool {
		k, _ := e.Payload[WorkAnswersKey].(string)
		return strings.TrimSpace(k) == ""
	})
	if a.store == nil || len(events) == 0 {
		return
	}
	if err := LeftShort(a.store, a.def.ID, events); err != nil {
		a.log.Warn("could not note an owner's question that was cut off", zap.Error(err))
	}
}
