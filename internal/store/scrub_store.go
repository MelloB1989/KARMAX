package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Scrub is the words of a deleted message, to be taken out of every table
// that may have copied them: the event that carried it, the turns and lanes
// that hold that event, and whatever was written from it since (a prompt, an
// answer that quotes it, a notice). What memory learnt from it is memory's own
// to forget (it is told through revision_outbox).
type Scrub struct {
	Chat     string    // the conversation it was said in
	EventIDs []string  // the ids its event may have
	Words    []string  // its texts; those its event still holds are added
	Since    time.Time // when it was stored: nothing older can quote it
}

// scrubbed is what stands where the words were.
const scrubbed = "(deleted)"

// scrubPrefix is how much of long words is looked for: a copy cut short is
// found by its beginning and taken out as far as it goes.
const scrubPrefix = 40

type scrubTable struct {
	name  string
	at    string // the DATETIME column the row's time is in; "" to look at every row
	event string // the column with the id of the event the row holds
	cols  []string
	where string
}

// scrubTables is every table whose text can come from a message somebody
// sent, besides channel_messages' own row and memory's tables (memory is told
// of the deletion). scrub_store_test.go names the rest and why.
var scrubTables = []scrubTable{
	{name: "event_log", at: "created_at", event: "event_id", cols: []string{"payload", "meta"}},
	{name: "agent_turns", at: "started_at", event: "event_id", cols: []string{"event_json", "error"}},
	{name: "lane_events", event: "event_id", cols: []string{"event_json", "error"}},
	{name: "event_dead_letters", at: "created_at", cols: []string{"last_error"}},
	{name: "events", at: "created_at", cols: []string{"payload", "meta"}},
	{name: "chat_history", at: "created_at", cols: []string{"content", "tool_calls", "metadata"}},
	{name: "app_messages", at: "created_at", cols: []string{"content"}},
	{name: "notifications", at: "created_at", cols: []string{"title", "body", "data"}},
	{name: "attention_items", at: "created_at", cols: []string{"title", "body", "reason"}},
	{name: "ops_asks", at: "created_at", cols: []string{"title", "body", "options_json", "reason"}},
	{name: "case_events", at: "created_at", cols: []string{"payload"}},
	{name: "tasks", at: "updated_at", cols: []string{"title", "goal", "progress", "reported", "last_error", "context"}},
	{name: "reviews", at: "created_at", cols: []string{"question", "context", "options", "answer", "resolution"}},
	{name: "deliveries", at: "created_at", cols: []string{"content"}},
	{name: "turn_sends", cols: []string{"content"}},
	{name: "chat_summaries", at: "summarized_at", cols: []string{"summary"}},
	{name: "agent_snapshots", at: "updated_at", cols: []string{"state_json", "last_err"}},
	{name: "channel_messages", at: "created_at", cols: []string{"content"}, where: "direction = 'outbound'"},
	{name: "attention_flushes", cols: []string{"content"}},
	{name: "subagent_runs", at: "started_at", cols: []string{"task", "result"}},
	{name: "loop_steps", at: "completed_at", cols: []string{"result"}},
	{name: "loop_triggers", cols: []string{"payload"}},
	{name: "timers", cols: []string{"payload"}},
	{name: "waiters", cols: []string{"match_json", "result_json"}},
	{name: "webhook_events", at: "received_at", cols: []string{"body"}},
	{name: "webhook_deliveries", at: "received_at", cols: []string{"detail", "body_sample"}},
	{name: "outreach_ledger", cols: []string{"detail"}},
	{name: "proposals", cols: []string{"title", "summary", "context", "proposed_action", "run_action", "decision_note", "result"}},
	{name: "sandbox_runs", at: "started_at", cols: []string{"task", "error", "log_tail"}},
	{name: "coding_sessions", cols: []string{"description", "output"}},
	{name: "audit_events", at: "created_at", cols: []string{"detail"}},
	{name: "work_events", cols: []string{"title", "outcome", "refs"}},
	{name: "state_outbox", cols: []string{"value"}},
	{name: "lane_state", cols: []string{"value"}},
	{name: "work_notes", cols: []string{"doc"}},
	{name: "work_places", cols: []string{"doc"}},
	{name: "work_decisions", cols: []string{"reason", "doc"}},
	{name: "work_deliveries", cols: []string{"doc"}},
	{name: "work_items", cols: []string{"doc"}},
	{name: "work_sessions", cols: []string{"doc"}},
	{name: "scheduled_jobs", cols: []string{"payload"}},
	{name: "cases", cols: []string{"title"}},
	{name: "device_actions", cols: []string{"payload", "result"}},
	{name: "mesh_messages", cols: []string{"body"}},
	{name: "attention_pages", cols: []string{"title", "reason", "outcome"}},
	{name: "loop_runs", at: "started_at", cols: []string{"error"}},
	{name: "kv_memory", cols: []string{"value"}},
	{name: "harness_sessions", cols: []string{"last_error"}},
}

// ScrubWords takes the words out of every table again: a turn under way when
// the message was deleted may have written them since.
func (s *Store) ScrubWords(x Scrub) error {
	if err := s.EnsureOpsAsks(); err != nil { // made on first use
		return err
	}
	return s.inTx(func(q workQuerier) error { return scrub(q, &x) })
}

func scrub(q workQuerier, x *Scrub) error {
	if err := scrubEvent(q, x); err != nil {
		return err
	}
	since := time.Now().Add(-30 * 24 * time.Hour)
	if !x.Since.IsZero() {
		since = x.Since
	}
	// Some rows' times were written in local time: a day's margin covers
	// every zone, and a row too many is only looked at.
	since = since.Add(-24 * time.Hour)
	var find []string
	for _, w := range x.Words {
		find = append(find, spellings(w)...)
	}
	if len(find) == 0 {
		return nil
	}
	for _, t := range scrubTables {
		if err := scrubText(q, t, x, find, since); err != nil {
			return fmt.Errorf("take deleted words out of %s: %w", t.name, err)
		}
	}
	return nil
}

// scrubEvent blanks the message's own event, whatever its words, and learns
// from it the words it was first said with: an edit replaced them elsewhere.
func scrubEvent(q workQuerier, x *Scrub) error {
	chat, _ := json.Marshal(x.Chat)
	for _, id := range x.EventIDs {
		for _, t := range []struct{ table, col string }{{"event_log", "payload"}, {"agent_turns", "event_json"}, {"lane_events", "event_json"}} {
			rows, err := q.Query(`SELECT `+t.col+` FROM `+t.table+` WHERE event_id = ?`, id)
			if err != nil {
				return err
			}
			var raws []string
			for rows.Next() {
				var raw string
				if err := rows.Scan(&raw); err != nil {
					rows.Close()
					return err
				}
				raws = append(raws, raw)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			for _, raw := range raws {
				// An id without its chat may be another chat's message.
				if !strings.Contains(raw, string(chat)) {
					continue
				}
				clean, words := blankEvent(raw)
				for _, w := range words {
					if !contains(x.Words, w) {
						x.Words = append(x.Words, w)
					}
				}
				if clean == raw {
					continue
				}
				if _, err := q.Exec(`UPDATE `+t.table+` SET `+t.col+` = ? WHERE event_id = ? AND `+t.col+` = ?`, clean, id, raw); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// saidIn are the fields of an event that hold what its sender wrote.
var saidIn = map[string]bool{"content": true, "text": true, "body": true, "attachments": true}

// blankEvent is an event without what its sender wrote, and those words.
func blankEvent(raw string) (string, []string) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return raw, nil
	}
	var words []string
	var walk func(v any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				s, isText := x.(string)
				switch {
				case strings.EqualFold(k, "attachments"):
					v[k] = nil
				case saidIn[strings.ToLower(k)] && isText:
					if strings.TrimSpace(s) != "" && s != scrubbed {
						words = append(words, s)
						v[k] = scrubbed
					}
				default:
					v[k] = walk(x)
				}
			}
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
		}
		return v
	}
	v = walk(v)
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	if enc.Encode(v) != nil {
		return raw, nil
	}
	if len(words) == 0 && !strings.Contains(strings.ToLower(raw), `"attachments":[`) {
		return raw, nil
	}
	return strings.TrimSpace(b.String()), words
}

func scrubText(q workQuerier, t scrubTable, x *Scrub, find []string, since time.Time) error {
	event := t.event
	if event == "" {
		event = `''`
	}
	for _, c := range t.cols {
		cond, args := likeAny(c, find)
		query := `SELECT ` + event + `, ` + c + ` FROM ` + t.name + ` WHERE (` + cond + `)`
		if t.at != "" {
			query += ` AND ` + t.at + ` >= ?`
			args = append(args, since.UTC().Format("2006-01-02 15:04:05"))
		}
		if t.where != "" {
			query += ` AND ` + t.where
		}
		rows, err := q.Query(query, args...)
		if err != nil {
			return err
		}
		var hits [][2]string
		for rows.Next() {
			var h [2]string
			if err := rows.Scan(&h[0], &h[1]); err != nil {
				rows.Close()
				return err
			}
			// Another message with the same words is that message's own.
			if strings.HasPrefix(h[0], "comms:") && !contains(x.EventIDs, h[0]) {
				continue
			}
			hits = append(hits, h)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, h := range hits {
			clean := x.clean(h[1])
			if clean == h[1] {
				continue
			}
			set, args := `UPDATE `+t.name+` SET `+c+` = ? WHERE `+c+` = ?`, []any{clean, h[1]}
			if t.event != "" {
				set, args = set+` AND `+t.event+` = ?`, append(args, h[0])
			}
			if t.where != "" {
				set += ` AND ` + t.where
			}
			if _, err := q.Exec(set, args...); err != nil {
				return err
			}
		}
	}
	return nil
}

func likeAny(col string, find []string) (string, []any) {
	var conds []string
	var args []any
	esc := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	for _, f := range find {
		conds = append(conds, col+` LIKE ? ESCAPE '!'`)
		args = append(args, "%"+esc.Replace(firstRunes(f, scrubPrefix))+"%")
	}
	return strings.Join(conds, " OR "), args
}

// spellings are the ways words stand in a text: as they are, and as JSON
// writes them, once and twice over.
func spellings(words string) []string {
	words = strings.TrimSpace(words)
	if words == "" || words == scrubbed {
		return nil
	}
	quote := func(s string, html bool) string {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(html)
		_ = e.Encode(s)
		return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(b.String()), `"`), `"`)
	}
	out := []string{words}
	for _, html := range []bool{true, false} {
		once := quote(words, html)
		for _, s := range []string{once, quote(once, html)} {
			if !contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// distinct reports whether words are unlikely to stand in a text by chance:
// a long phrase, or a code of letters and digits. Others are taken out only of
// a row that names the message's conversation or its event, so that deleting
// "see you at 10" leaves everybody else's "see you at 10" alone.
func distinct(words string) bool {
	words = strings.TrimSpace(words)
	n := utf8.RuneCountInString(words)
	if strings.IndexFunc(words, unicode.IsSpace) >= 0 {
		return n >= 20
	}
	return n >= 8 && strings.IndexFunc(words, unicode.IsDigit) >= 0 && strings.IndexFunc(words, unicode.IsLetter) >= 0
}

// clean is a row's text with the message's words taken out.
func (x *Scrub) clean(text string) string {
	linked := x.Chat != "" && strings.Contains(text, x.Chat)
	for _, id := range x.EventIDs {
		linked = linked || strings.Contains(text, id)
	}
	var words []string
	for _, w := range x.Words {
		if w = strings.TrimSpace(w); w != "" && w != scrubbed && (linked || distinct(w)) {
			words = append(words, w)
		}
	}
	if len(words) == 0 {
		return text
	}
	return cleanText(text, "", words)
}

// proseIn are the JSON fields that hold text even when it is one word.
var proseIn = map[string]bool{"content": true, "text": true, "body": true, "title": true, "message": true,
	"prompt": true, "summary": true, "reply": true, "goal": true, "caption": true, "question": true}

// cleanText takes words out of a text, or out of each string of a JSON
// document. A JSON string that is one bare word under a field that does not
// hold text is a name or a state ("whatsapp", "done"), never touched.
func cleanText(text, field string, words []string) string {
	if t := strings.TrimSpace(text); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		dec := json.NewDecoder(strings.NewReader(t))
		dec.UseNumber()
		var v any
		if dec.Decode(&v) == nil && !dec.More() {
			changed := false
			var walk func(v any, field string) any
			walk = func(v any, field string) any {
				switch v := v.(type) {
				case string:
					c := cleanText(v, field, words)
					changed = changed || c != v
					return c
				case map[string]any:
					for k := range v {
						v[k] = walk(v[k], k)
					}
				case []any:
					for i := range v {
						v[i] = walk(v[i], field)
					}
				}
				return v
			}
			v = walk(v, field)
			if !changed {
				return text
			}
			var b bytes.Buffer
			if json.NewEncoder(&b).Encode(v) != nil {
				return text
			}
			return strings.TrimSpace(b.String())
		}
	}
	if field != "" && !proseIn[strings.ToLower(field)] && strings.IndexFunc(strings.TrimSpace(text), unicode.IsSpace) < 0 &&
		!(len(words) > 0 && anyDistinct(words)) {
		return text
	}
	var find []string
	for _, w := range words {
		find = append(find, spellings(w)...)
	}
	return without(text, find)
}

func anyDistinct(words []string) bool {
	for _, w := range words {
		if distinct(w) {
			return true
		}
	}
	return false
}

// without is text with every one of find taken out, as whole words; a copy
// cut short is found by its first scrubPrefix characters.
func without(text string, find []string) string {
	for _, f := range find {
		head := firstRunes(f, scrubPrefix)
		var b strings.Builder
		rest := text
		for {
			i := strings.Index(rest, head)
			if i < 0 {
				break
			}
			// The spelling that goes on longest from here is the one written.
			end := i + len(head)
			for _, g := range find {
				if !strings.HasPrefix(g, head) {
					continue
				}
				n := len(head)
				for n < len(g) && i+n < len(rest) && rest[i+n] == g[n] {
					n++
				}
				end = max(end, i+n)
			}
			for end < len(rest) && !utf8.RuneStart(rest[end]) {
				end-- // never inside a character
			}
			if edge(rest[:i], true) && (edge(rest[end:], false) || end-i > len(head)) {
				b.WriteString(rest[:i] + scrubbed)
			} else {
				b.WriteString(rest[:end])
			}
			rest = rest[end:]
		}
		text = b.String() + rest
	}
	return text
}

// edge reports whether a word can begin after (or end before) s.
func edge(s string, before bool) bool {
	if s == "" {
		return true
	}
	if before {
		for _, e := range []string{`\n`, `\t`, `\r`} {
			if strings.HasSuffix(s, e) {
				return true
			}
		}
		r, _ := utf8.DecodeLastRuneInString(s)
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}
	r, _ := utf8.DecodeRuneInString(s)
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func firstRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

func contains(xs []string, x string) bool {
	for _, s := range xs {
		if s == x {
			return true
		}
	}
	return false
}
