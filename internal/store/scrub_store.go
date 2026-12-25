package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Scrub is a deleted message, to be taken out of the rows that say they came
// from it: its event, the turns and lanes that hold that event, and what was
// written down under them. A row is found by that link alone, never by its
// text: the same words elsewhere are somebody else's. What memory learnt from
// it is memory's own to forget (it is told through revision_outbox).
type Scrub struct {
	Chat     string    // the conversation it was said in
	EventIDs []string  // the ids its event may have
	Words    []string  // its texts; those its event still holds are added
	Since    time.Time // when it was stored; a chat's summary made before is without it
	Deleted  time.Time // when its deletion was taken; zero is now
}

// scrubbed is what stands where the words were.
const scrubbed = "(deleted)"

// scrubPrefix is the least of long words that is taken for a copy cut short.
const scrubPrefix = 40

// scrubLink is what a table's link column names.
type scrubLink int

const (
	linkEvent scrubLink = iota // the message's event
	linkTurn                   // the turn that read it: its event, or its lane's batch
	linkItem                   // a work item the event started
	linkState                  // the copy of such an item, or of a note on the event
)

type scrubTable struct {
	name  string
	link  string // the column that says where the row came from
	to    scrubLink
	event string   // the column with the event itself, blanked whatever it says
	cols  []string // texts that may quote the message: only its words are taken out
}

// scrubTables is every table with a link to the message its words came from,
// besides channel_messages' own row and memory's tables. A record of what
// KARMAX decided, sent or was asked is never among them, linked or not;
// scrub_store_test.go names the rest and why.
var scrubTables = []scrubTable{
	{name: "event_log", link: "event_id", event: "payload", cols: []string{"meta"}},
	{name: "events", link: "id", event: "payload", cols: []string{"meta"}},
	{name: "agent_turns", link: "event_id", event: "event_json", cols: []string{"error"}},
	{name: "lane_events", link: "event_id", event: "event_json", cols: []string{"error"}},
	{name: "loop_triggers", link: "event_id", event: "payload"},
	{name: "waiters", link: "event_id", event: "result_json"},
	{name: "event_dead_letters", link: "event_id", cols: []string{"last_error"}},
	{name: "chat_history", link: "turn_id", to: linkTurn, cols: []string{"content"}},
	{name: "chat_summarized", link: "turn_id", to: linkTurn, cols: []string{"content"}},
	{name: "work_events", link: "event_id", cols: []string{"what", "title", "outcome", "refs"}},
	{name: "work_notes", link: "event_id", cols: []string{"doc"}},
	{name: "work_deliveries", link: "event_id", cols: []string{"doc"}},
	{name: "work_items", link: "id", to: linkItem, cols: []string{"doc"}},
	{name: "state_outbox", link: "skey", to: linkState, cols: []string{"value"}},
}

// ScrubWords takes a deleted message out of the rows linked to it again: a
// turn under way when it was deleted may have written them since.
func (s *Store) ScrubWords(x Scrub) error {
	return s.inTx(func(q workQuerier) error { return scrub(q, &x) })
}

func scrub(q workQuerier, x *Scrub) error {
	links := map[scrubLink][]string{}
	for _, id := range x.EventIDs {
		ours, err := x.ours(q, id)
		if err != nil {
			return err
		}
		if ours {
			links[linkEvent] = append(links[linkEvent], id)
		}
	}
	if len(links[linkEvent]) == 0 {
		return dropFoundWords(q, x)
	}
	// A run the message woke has a trigger of its own, with the message in it.
	for _, id := range links[linkEvent] {
		waits, err := column(q, `SELECT id FROM waiters WHERE event_id = ?`, id)
		if err != nil {
			return fmt.Errorf("find what came from a deleted message: %w", err)
		}
		for _, w := range waits {
			links[linkEvent] = append(links[linkEvent], ResumeEventID(w))
		}
	}
	// The events first: they still hold the words the message was first said
	// with, which an edit has replaced elsewhere.
	for _, t := range scrubTables {
		if t.event == "" {
			continue
		}
		if err := rewrite(q, t, t.event, links[t.to], func(raw string) string {
			clean, words := blankEvent(raw)
			for _, w := range words {
				if !contains(x.Words, w) {
					x.Words = append(x.Words, w)
				}
			}
			return clean
		}); err != nil {
			return err
		}
	}
	if err := findLinks(q, links); err != nil {
		return err
	}
	if err := scrubTurns(q, x, links[linkEvent], links[linkTurn]); err != nil {
		return err
	}
	if err := scrubShort(q, x, links[linkEvent]); err != nil {
		return err
	}
	if err := dropChatSummary(q, x); err != nil {
		return err
	}
	if err := dropFoundWords(q, x); err != nil {
		return err
	}
	for _, t := range scrubTables {
		if t.to == linkTurn {
			continue
		}
		for _, c := range t.cols {
			if err := rewrite(q, t, c, links[t.to], x.clean); err != nil {
				return err
			}
		}
	}
	return nil
}

// scrubShort takes the words out of the short-term values a loop wrote while
// it handled the message's event.
func scrubShort(q workQuerier, x *Scrub, events []string) error {
	for _, id := range events {
		rows, err := q.Query(`SELECT k.grp, k.key, k.value FROM kv_sources s JOIN kv_memory k ON k.grp = s.grp AND k.key = s.key WHERE s.event_id = ?`, id)
		if err != nil {
			return fmt.Errorf("take deleted words out of kv_memory: %w", err)
		}
		var found [][3]string
		for rows.Next() {
			var r [3]string
			if err := rows.Scan(&r[0], &r[1], &r[2]); err != nil {
				rows.Close()
				return err
			}
			found = append(found, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range found {
			if now := x.cleanEcho(x.clean(r[2]), ""); now != r[2] {
				if _, err := q.Exec(`UPDATE kv_memory SET value = ? WHERE grp = ? AND key = ?`, now, r[0], r[1]); err != nil {
					return fmt.Errorf("take deleted words out of kv_memory: %w", err)
				}
			}
		}
	}
	return nil
}

// summaryUnderWay is how long after a deletion a chat's summary may still have
// been made from what was read before it.
const summaryUnderWay = 5 * time.Minute

// dropChatSummary removes the summary of the message's chat when the message
// may be in it: the loop that keeps it makes it anew.
func dropChatSummary(q workQuerier, x *Scrub) error {
	var made sql.NullTime
	switch err := q.QueryRow(`SELECT summarized_at FROM chat_summaries WHERE chat_jid = ?`, x.Chat).Scan(&made); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read a chat's summary: %w", err)
	}
	deleted := x.Deleted
	if deleted.IsZero() {
		deleted = time.Now()
	}
	if made.Valid && (made.Time.Before(x.Since) || made.Time.After(deleted.Add(summaryUnderWay))) {
		return nil
	}
	if _, err := q.Exec(`DELETE FROM chat_summaries WHERE chat_jid = ?`, x.Chat); err != nil {
		return fmt.Errorf("drop a chat's summary: %w", err)
	}
	return nil
}

// ours reports whether an event id is this message's. One of the older forms
// names no chat, so it may be another chat's message: what is kept of that
// event says which.
func (x *Scrub) ours(q workQuerier, id string) (bool, error) {
	chat, _ := json.Marshal(x.Chat)
	other := false
	for _, t := range scrubTables {
		if t.event == "" {
			continue
		}
		raws, err := column(q, `SELECT `+t.event+` FROM `+t.name+` WHERE `+t.link+` = ?`, id)
		if err != nil {
			return false, fmt.Errorf("read a deleted message's event in %s: %w", t.name, err)
		}
		for _, raw := range raws {
			if strings.Contains(raw, string(chat)) {
				return true, nil
			}
			other = other || strings.TrimSpace(raw) != "" && raw != "{}"
		}
	}
	return !other, nil
}

// findLinks adds what the message's events lead to: turns, work items and the
// copies of those.
func findLinks(q workQuerier, links map[scrubLink][]string) error {
	links[linkTurn] = append(links[linkTurn], links[linkEvent]...)
	for _, id := range links[linkEvent] {
		for _, l := range []struct {
			to    scrubLink
			query string
		}{
			{linkTurn, `SELECT batch_id FROM lane_events WHERE event_id = ? AND batch_id <> ''`},
			// An item the event only joined was named by somebody else.
			{linkItem, `SELECT item_id FROM work_events WHERE event_id = ? AND how = 'new'`},
		} {
			found, err := column(q, l.query, id)
			if err != nil {
				return fmt.Errorf("find what came from a deleted message: %w", err)
			}
			links[l.to] = append(links[l.to], found...)
		}
		// The keys internal/work gives the copies (itemKey, noteKey).
		for _, c := range []struct{ kind, from string }{
			{"/item/", `FROM work_items WHERE id IN (SELECT item_id FROM work_events WHERE event_id = ? AND how = 'new') ORDER BY id`},
			{"/note/", `FROM work_notes WHERE event_id = ? ORDER BY id`},
		} {
			ids, err := column(q, `SELECT id `+c.from, id)
			if err != nil {
				return fmt.Errorf("find what came from a deleted message: %w", err)
			}
			in, err := column(q, `SELECT boundary `+c.from, id)
			if err != nil {
				return fmt.Errorf("find what came from a deleted message: %w", err)
			}
			for i := range min(len(ids), len(in)) {
				links[linkState] = append(links[linkState], in[i]+c.kind+ids[i])
			}
		}
	}
	return nil
}

// rewrite passes one column of the linked rows through clean.
func rewrite(q workQuerier, t scrubTable, col string, ids []string, clean func(string) string) error {
	for _, id := range ids {
		olds, err := column(q, `SELECT DISTINCT `+col+` FROM `+t.name+` WHERE `+t.link+` = ?`, id)
		if err != nil {
			return fmt.Errorf("take deleted words out of %s: %w", t.name, err)
		}
		for _, old := range olds {
			now := clean(old)
			if now == old {
				continue
			}
			if _, err := q.Exec(`UPDATE `+t.name+` SET `+col+` = ? WHERE `+t.link+` = ? AND `+col+` = ?`, now, id, old); err != nil {
				return fmt.Errorf("take deleted words out of %s: %w", t.name, err)
			}
		}
	}
	return nil
}

// column is a query's one text column; NULL reads as "".
func column(q workQuerier, query string, args ...any) ([]string, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v sql.NullString
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v.String)
	}
	return out, rows.Err()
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
	if line := strings.Join(strings.Fields(words), " "); line != words {
		out = append(out, line) // as a title has it
	}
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
// a long phrase, or a code of letters and digits.
func distinct(words string) bool {
	words = strings.TrimSpace(words)
	n := utf8.RuneCountInString(words)
	if strings.IndexFunc(words, unicode.IsSpace) >= 0 {
		return n >= 20
	}
	return n >= 8 && strings.IndexFunc(words, unicode.IsDigit) >= 0 && strings.IndexFunc(words, unicode.IsLetter) >= 0
}

// clean is a linked row's text with the message's words taken out.
func (x *Scrub) clean(text string) string {
	var words []string
	for _, w := range x.Words {
		if w = strings.TrimSpace(w); w != "" && w != scrubbed {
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
	return cleanFields(text, field, words, false)
}

// cleanFields is cleanText; with every, no field is spared, and a number that
// is one of the words becomes null.
func cleanFields(text, field string, words []string, every bool) string {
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
					c := cleanFields(v, field, words, every)
					changed = changed || c != v
					return c
				case json.Number:
					if every && contains(words, v.String()) {
						changed = true
						return nil
					}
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
	if !every && field != "" && !proseIn[strings.ToLower(field)] && strings.IndexFunc(strings.TrimSpace(text), unicode.IsSpace) < 0 &&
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
// cut short is found by its first scrubPrefix characters, and is one only where
// the text ends or says that it is cut: a text that goes on otherwise is
// another message with the same beginning.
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
			end, whole := i+len(head), false
			for _, g := range find {
				if !strings.HasPrefix(g, head) {
					continue
				}
				n := len(head)
				for n < len(g) && i+n < len(rest) && rest[i+n] == g[n] {
					n++
				}
				if at := i + n; at > end || at == end && n == len(g) {
					end, whole = at, n == len(g)
				}
			}
			for end < len(rest) && !utf8.RuneStart(rest[end]) {
				end-- // never inside a character
			}
			if edge(rest[:i], true) && (whole && (edge(rest[end:], false) || end-i > len(head)) || !whole && cutAt(rest[end:])) {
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

// cutAt reports whether a text was cut where rest begins.
func cutAt(rest string) bool {
	for _, e := range []string{"…", "...", `"`, `\"`} {
		if strings.HasPrefix(rest, e) {
			return true
		}
	}
	return rest == ""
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
