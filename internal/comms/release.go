package comms

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.uber.org/zap"
)

// A send whose outcome is unknown is made again only when the operator says
// so in one closed form, "send again 2", which the host reads: no model judges
// what they meant. Each such send has a number (SendRecord.No), given when the
// operator is first told or asked of it.

// releaseKept is how long a release waits for the send it lets through.
const releaseKept = time.Hour

// numberKept is how long the operator's reply to a number counts.
const numberKept = 24 * time.Hour

// refusals are the marks that turn an answer round, whatever words stand with
// them; every other emoji is ignored.
const refusals = "👎❌🚫🛑⛔✋✖"

var againForm = regexp.MustCompile(`^send again ([0-9]{1,9})$`)

// sendAgain reads the closed form.
func sendAgain(text string) (no int, ok bool) {
	if strings.ContainsAny(text, refusals) {
		return 0, false
	}
	plain := strings.Map(func(r rune) rune {
		if r == '\u200d' || unicode.In(r, unicode.So, unicode.Sk, unicode.Mn, unicode.Me) {
			return -1
		}
		return unicode.ToLower(r)
	}, text)
	plain = strings.Join(strings.Fields(strings.TrimSuffix(strings.TrimSpace(plain), ".")), " ")
	got := againForm.FindStringSubmatch(plain)
	if got == nil {
		return 0, false
	}
	no, _ = strconv.Atoi(got[1])
	return no, no > 0
}

// AgainLine is what the operator replies to have a send made again.
func AgainLine(no int) string { return fmt.Sprintf("send again %d", no) }

// ReleaseSend is Manager.ReleaseSend on the process's manager.
func ReleaseSend(text string, at time.Time) (SendRecord, bool) {
	return defaultManager.Load().ReleaseSend(text, at)
}

// ReleaseSend lets one send of unknown outcome be made again, once, when text
// is the operator's "send again <number>", said at a time after they were told
// or asked of it and within a day (numberKept). The caller vouches that the operator wrote it, in their own direct chat or the
// app.
func (m *Manager) ReleaseSend(text string, at time.Time) (SendRecord, bool) {
	if m == nil || m.store == nil || !SendOnce() {
		return SendRecord{}, false
	}
	no, ok := sendAgain(text)
	if !ok {
		return SendRecord{}, false
	}
	rows, err := m.store.KVList(sendsGroup)
	if err != nil {
		m.log.Warn("could not read the send ledger; nothing is released", zap.Error(err))
		return SendRecord{}, false
	}
	var key string
	var found SendRecord
	open := 0
	for _, row := range rows {
		var r SendRecord
		if json.Unmarshal([]byte(row.Value), &r) != nil {
			continue
		}
		if r.Again == no && r.State == SendSent {
			m.repliedAgain(row.Key, r)
		}
		if r.No == 0 || r.State != SendUnknown || r.No != no {
			continue
		}
		key, found = row.Key, r
		open++
	}
	if open != 1 || !at.After(found.Asked) || at.Sub(found.Asked) > numberKept || time.Since(found.Asked) > numberKept {
		return SendRecord{}, false
	}
	next := found
	next.Released, next.Claim = time.Now(), newID()
	raw, _ := json.Marshal(next)
	won, err := m.store.KVReplaceIf(sendsGroup, key, found.Claim, string(raw), unsettledKept)
	if err != nil {
		m.log.Warn("could not write down that the operator released a send", zap.Error(err))
	}
	return next, err == nil && won
}

// usedReply reports a repeat, asked for in turn, that may only be the reply
// that already let r go: from the turn that sent r or one that is not known, or
// after the reply was read once more. Any other turn asks for it anew.
func (r SendRecord) usedReply(turn string) bool {
	if r.Again == 0 {
		return false
	}
	return time.Since(r.Replied) < releaseKept ||
		(turn == "" || r.Turn == "" || turn == r.Turn) && time.Since(r.At) < releaseKept
}

// repliedAgain notes that the reply which let r go was read once more.
func (m *Manager) repliedAgain(key string, r SendRecord) {
	r.Replied = time.Now()
	raw, _ := json.Marshal(r)
	if _, err := m.store.KVReplaceIf(sendsGroup, key, r.Claim, string(raw), numberKept); err != nil {
		m.log.Warn("could not write down that a used reply was read again", zap.Error(err))
	}
}

// number gives a send of unknown outcome its number, unless it has one that
// still counts. A number is never used twice while a send may still have it.
func (m *Manager) number(r *SendRecord) {
	if r.No != 0 && time.Since(r.Asked) < numberKept {
		return
	}
	r.No = 0
	type counter struct {
		Claim string
		N     int
	}
	for range 5 {
		next := counter{Claim: newID(), N: 1}
		raw, _ := json.Marshal(next)
		won, _, err := m.store.KVClaim(noticeGroup, numberKey, string(raw), 2*unsettledKept)
		if err == nil && !won {
			var prev counter
			had, found, gerr := m.store.KVGet(noticeGroup, numberKey)
			if gerr != nil || !found || json.Unmarshal([]byte(had), &prev) != nil {
				continue
			}
			next.N = prev.N + 1
			raw, _ = json.Marshal(next)
			won, err = m.store.KVReplaceIf(noticeGroup, numberKey, prev.Claim, string(raw), 2*unsettledKept)
		}
		if err == nil && won {
			r.No, r.Asked = next.N, time.Now()
			return
		}
	}
	m.log.Warn("could not number a send of unknown outcome; it cannot be released yet")
}
