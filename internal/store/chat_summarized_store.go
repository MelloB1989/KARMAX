package store

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// A compaction's summary is linked to the turns it was made from, so that a
// deleted message is not read on in it: the summary is undone at once and
// made again from those turns, without the message (RemakeSummary).

// summarizedKept is how long the text of a summed-up turn is kept to make its
// summary again; the link stays as long as the summary.
const summarizedKept = 30 * 24 * time.Hour

func writePlaces(ps []Place) string {
	if len(ps) == 0 {
		return ""
	}
	raw, _ := json.Marshal(ps)
	return string(raw)
}

func readPlaces(s string) (ps []Place) {
	if json.Unmarshal([]byte(s), &ps) != nil {
		return nil
	}
	return ps
}

// keepSummarized links a compaction's summary to the messages it replaces, and
// gives the messages it keeps their turns again, which the caller does not
// have. It runs before the old history is cleared. The texts are kept only
// while revisions are on (KARMAX_COMMS_REVISIONS): nothing else makes a
// summary again.
func keepSummarized(q workQuerier, agentID string, messages []StoredChatMessage) error {
	rows, err := q.Query(`SELECT id, role, content, turn_id, places FROM chat_history WHERE agent_id = ? ORDER BY created_at ASC`, agentID)
	if err != nil {
		return err
	}
	type was struct {
		id, role, content, turn, places string
		now                             int // the message it is kept as, or -1
	}
	var old []*was
	same := map[string][]*was{}
	for rows.Next() {
		w := &was{now: -1}
		if err := rows.Scan(&w.id, &w.role, &w.content, &w.turn, &w.places); err != nil {
			rows.Close()
			return err
		}
		old = append(old, w)
		k := w.role + "\x00" + w.content
		same[k] = append(same[k], w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// The newest are the ones kept: matched from the end.
	summary := ""
	for i := len(messages) - 1; i >= 0; i-- {
		m := &messages[i]
		k := m.Role + "\x00" + m.Content
		if n := len(same[k]); n > 0 {
			w := same[k][n-1]
			same[k], w.now = same[k][:n-1], i
			if m.TurnID == "" {
				m.TurnID, m.Places = w.turn, readPlaces(w.places)
			}
		} else if m.Role == "system" && m.Content != "" {
			summary = m.ID
		}
	}
	// What an earlier summary was made from belongs to the one it went into.
	linked := map[string]bool{}
	for _, w := range old {
		if w.role != "system" {
			continue
		}
		into := summary
		if w.now >= 0 {
			into = messages[w.now].ID
		}
		had, err := column(q, `SELECT id FROM chat_summarized WHERE summary_id = ?`, w.id)
		if err != nil {
			return err
		}
		linked[w.id] = len(had) > 0
		if into == "" {
			_, err = q.Exec(`DELETE FROM chat_summarized WHERE summary_id = ?`, w.id)
		} else {
			_, err = q.Exec(`UPDATE chat_summarized SET summary_id = ? WHERE summary_id = ?`, into, w.id)
		}
		if err != nil {
			return err
		}
	}
	if summary == "" {
		return nil
	}
	var from []*was
	for _, w := range old {
		if w.now < 0 && w.content != "" && !linked[w.id] {
			from = append(from, w)
		}
	}
	if len(from) == 0 {
		for _, w := range old { // the caller left nothing out: it may be made of any
			if !linked[w.id] {
				from = append(from, w)
			}
		}
	}
	last, err := column(q, `SELECT pos FROM chat_summarized WHERE agent_id = ? ORDER BY pos DESC LIMIT 1`, agentID)
	if err != nil {
		return err
	}
	pos := 0
	if len(last) > 0 {
		pos, _ = strconv.Atoi(last[0])
	}
	keep := os.Getenv("KARMAX_COMMS_REVISIONS") == "1"
	now := time.Now()
	for _, w := range from {
		pos++
		if !keep {
			w.content, w.places = "", ""
		}
		if _, err := q.Exec(`INSERT INTO chat_summarized (id, agent_id, summary_id, turn_id, pos, role, content, places, dropped, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?)`,
			summary+"/"+w.id, agentID, summary, w.turn, pos, w.role, w.content, w.places, now.Unix()); err != nil {
			return err
		}
	}
	_, err = q.Exec(`UPDATE chat_summarized SET content = '', places = '' WHERE agent_id = ? AND at < ? AND content <> ''`,
		agentID, now.Add(-summarizedKept).Unix())
	return err
}

// chatScrubbedGroup marks, by agent, when a deletion last changed the stored
// conversation: a session that holds it in memory reads it again.
const chatScrubbedGroup = "chat.scrubbed"

// ChatScrubbed is a mark that changes whenever a deletion changed an agent's
// stored conversation.
func (s *Store) ChatScrubbed(agentID string) (string, error) {
	mark, _, err := s.KVGet(chatScrubbedGroup, agentID)
	return mark, err
}

func markChatScrubbed(q workQuerier, agentID string) error {
	if _, err := q.Exec(`DELETE FROM kv_memory WHERE grp = ? AND key = ?`, chatScrubbedGroup, agentID); err != nil {
		return err
	}
	_, err := q.Exec(`INSERT INTO kv_memory (grp, key, value, created_at, updated_at) VALUES (?, ?, ?, datetime('now'), datetime('now'))`,
		chatScrubbedGroup, agentID, strconv.FormatInt(time.Now().UnixNano(), 36))
	return err
}

// UndoneSummaries are an agent's summaries a deletion undid whose turns are
// still there to make them again.
func (s *Store) UndoneSummaries(agentID string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return column(storeQuerier{s}, `SELECT h.id FROM chat_history h WHERE h.agent_id = ? AND h.role = 'system' AND h.content = ''
AND EXISTS (SELECT 1 FROM chat_summarized c WHERE c.summary_id = h.id AND c.content <> '')`, agentID)
}

// SummarizedTurns are the messages a summary was made from, oldest first, as
// deletions left them.
func (s *Store) SummarizedTurns(summaryID string) ([]StoredChatMessage, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return summarizedTurns(storeQuerier{s}, summaryID)
}

func summarizedTurns(q workQuerier, summaryID string) ([]StoredChatMessage, error) {
	rows, err := q.Query(`SELECT id, agent_id, role, content FROM chat_summarized WHERE summary_id = ? AND content <> '' ORDER BY pos`, summaryID)
	if err != nil {
		return nil, fmt.Errorf("read what a summary was made from: %w", err)
	}
	defer rows.Close()
	var out []StoredChatMessage
	for rows.Next() {
		var m StoredChatMessage
		if err := rows.Scan(&m.ID, &m.AgentID, &m.Role, &m.Content); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// RemakeSummary writes an undone summary again, made from the given turns,
// unless a deletion has changed those meanwhile.
func (s *Store) RemakeSummary(summaryID, content string, from []StoredChatMessage) (ok bool, err error) {
	err = s.inTx(func(q workQuerier) error {
		ok = false
		now, err := summarizedTurns(q, summaryID)
		if err != nil || len(now) != len(from) || len(now) == 0 {
			return err
		}
		for i := range now {
			if now[i].ID != from[i].ID || now[i].Content != from[i].Content {
				return nil
			}
		}
		if _, err := q.Exec(`UPDATE chat_history SET content = ?, tokens = ? WHERE id = ? AND role = 'system' AND content = ''`,
			content, len(content)/4, summaryID); err != nil {
			return err
		}
		ok = true
		return markChatScrubbed(q, now[0].AgentID)
	})
	return ok && err == nil, err
}

// scrubTurns takes a deleted message out of what the turns that read it left
// in the conversation, and undoes the summaries made from them.
func scrubTurns(q workQuerier, x *Scrub, events, turns []string) error {
	agents := map[string]bool{}
	undo := map[string]bool{}
	for _, table := range []string{"chat_history", "chat_summarized"} {
		for _, turn := range turns {
			type row struct{ id, agent, content, places, summary, dropped string }
			cols := `id, agent_id, content, places, '', ''`
			if table == "chat_summarized" {
				cols = `id, agent_id, content, places, summary_id, dropped`
			}
			rows, err := q.Query(`SELECT `+cols+` FROM `+table+` WHERE turn_id = ?`, turn)
			if err != nil {
				return fmt.Errorf("take deleted words out of %s: %w", table, err)
			}
			var all []row
			for rows.Next() {
				var r row
				if err := rows.Scan(&r.id, &r.agent, &r.content, &r.places, &r.summary, &r.dropped); err != nil {
					rows.Close()
					return err
				}
				all = append(all, r)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, r := range all {
				content, places := x.cleanTurn(r.content, r.places, events, contains(events, turn))
				if content != r.content {
					if _, err := q.Exec(`UPDATE `+table+` SET content = ?, places = ? WHERE id = ?`, content, places, r.id); err != nil {
						return fmt.Errorf("take deleted words out of %s: %w", table, err)
					}
					agents[r.agent] = true
				}
				if table != "chat_summarized" {
					continue
				}
				dropped := strings.Fields(r.dropped)
				for _, e := range events {
					if !contains(dropped, e) {
						dropped = append(dropped, e)
						undo[r.summary], agents[r.agent] = true, true
					}
				}
				if now := strings.Join(dropped, " "); now != r.dropped {
					if _, err := q.Exec(`UPDATE chat_summarized SET dropped = ? WHERE id = ?`, now, r.id); err != nil {
						return err
					}
				}
			}
		}
	}
	for id := range undo {
		if _, err := q.Exec(`UPDATE chat_history SET content = '', tokens = 0 WHERE id = ? AND role = 'system'`, id); err != nil {
			return fmt.Errorf("undo a summary: %w", err)
		}
	}
	for agent := range agents {
		if err := markChatScrubbed(q, agent); err != nil {
			return err
		}
	}
	return nil
}

// cleanTurn is a turn's text without the message's words. Where each event
// stands is known: the words go everywhere but in what the other events said.
// Otherwise, in a turn of several events, they go where they are a line of
// their own, after a name or not, and only when there is none such everywhere.
func (x *Scrub) cleanTurn(text, places string, events []string, alone bool) (string, string) {
	ps := readPlaces(places)
	if len(ps) == 0 {
		if !alone {
			if own := x.cleanLines(text); own != text {
				return own, places
			}
		}
		return x.clean(text), places
	}
	var b strings.Builder
	at := 0
	for i := range ps {
		p := &ps[i]
		if p.At < at || p.Len < 0 || p.At+p.Len > len(text) {
			return x.clean(text), "" // not this text's places
		}
		b.WriteString(x.clean(text[at:p.At]))
		at = p.At + p.Len
		said := text[p.At:at]
		if contains(events, p.Event) {
			said = x.clean(said)
		}
		p.At, p.Len = b.Len(), len(said)
		b.WriteString(said)
	}
	b.WriteString(x.clean(text[at:]))
	return b.String(), writePlaces(ps)
}

// cleanLines takes the message's words out where they fill a line, or lines,
// after nothing but a name.
func (x *Scrub) cleanLines(text string) string {
	const quotes = "\"“”'"
	for _, words := range x.Words {
		for _, w := range spellings(words) {
			var b strings.Builder
			rest := text
			for {
				i := strings.Index(rest, w)
				if i < 0 {
					break
				}
				end := i + len(w)
				before := b.String() + rest[:i]
				before = strings.TrimRight(strings.TrimRight(before[strings.LastIndexByte(before, '\n')+1:], quotes), " ")
				after, _, _ := strings.Cut(rest[end:], "\n")
				b.WriteString(rest[:i])
				if (before == "" || strings.HasSuffix(before, ":")) && strings.Trim(after, quotes+" ") == "" {
					b.WriteString(scrubbed)
				} else {
					b.WriteString(w)
				}
				rest = rest[end:]
			}
			text = b.String() + rest
		}
	}
	return text
}
