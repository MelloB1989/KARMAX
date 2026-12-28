package store

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// notScrubbed are the tables a deletion does not look in, and why. A new
// table fails the test below until it is here or in scrubTables.
var notScrubbed = map[string]string{
	"memory_routes":              "ids, a hash and probabilities: never a memory's words",
	"notifications":              "what KARMAX told or sent somebody: a record of what it did",
	"attention_items":            "what KARMAX told or sent somebody: a record of what it did",
	"ops_asks":                   "what KARMAX told or sent somebody: a record of what it did",
	"deliveries":                 "what KARMAX told or sent somebody: a record of what it did",
	"turn_sends":                 "what KARMAX told or sent somebody: a record of what it did",
	"attention_flushes":          "what KARMAX told or sent somebody: a record of what it did",
	"attention_pages":            "what KARMAX told or sent somebody: a record of what it did",
	"outreach_ledger":            "what KARMAX told or sent somebody: a record of what it did",
	"mesh_messages":              "what KARMAX told or sent somebody: a record of what it did",
	"lane_state":                 "what KARMAX told or sent somebody: a record of what it did",
	"channel_messages":           "what KARMAX told or sent somebody: a record of what it did",
	"app_messages":               "what the operator wrote",
	"tasks":                      "a job, an approval, an audit or a decision: never changed",
	"reviews":                    "a job, an approval, an audit or a decision: never changed",
	"proposals":                  "a job, an approval, an audit or a decision: never changed",
	"scheduled_jobs":             "a job, an approval, an audit or a decision: never changed",
	"timers":                     "a job, an approval, an audit or a decision: never changed",
	"device_actions":             "a job, an approval, an audit or a decision: never changed",
	"audit_events":               "a job, an approval, an audit or a decision: never changed",
	"loop_runs":                  "a job, an approval, an audit or a decision: never changed",
	"sandbox_runs":               "a job, an approval, an audit or a decision: never changed",
	"subagent_runs":              "a job, an approval, an audit or a decision: never changed",
	"coding_sessions":            "a job, an approval, an audit or a decision: never changed",
	"harness_sessions":           "a job, an approval, an audit or a decision: never changed",
	"cases":                      "a job, an approval, an audit or a decision: never changed",
	"case_events":                "may quote a message, and has no link to it: left alone",
	"chat_summaries":             "dropped when the message may be in it (dropChatSummary)",
	"memory_find_notes":          "a note that quotes the message is dropped, and built again from the note as memory has it (dropFoundWords)",
	"memory_merge_undo":          "what a merge replaced: a row with a note from the message is dropped (dropFoundWords)",
	"memory_merge_pairs":         "names, ids, settings, counters or states",
	"memory_find_docs":           "names, ids, settings, counters or states",
	"kv_sources":                 "names, ids, settings, counters or states",
	"agent_snapshots":            "written and read by nothing (SaveAgentState has no caller): the model never sees it",
	"loop_steps":                 "may quote a message, and has no link to it: left alone",
	"webhook_events":             "may quote a message, and has no link to it: left alone",
	"webhook_deliveries":         "may quote a message, and has no link to it: left alone",
	"work_sessions":              "may quote a message, and has no link to it: left alone",
	"memory_copies":              "names, ids, settings, counters or states",
	"kv_memory":                  "a loop's values by kv_sources (scrubShort); the rest has no link to a message, or records what KARMAX did",
	"attention_conditions":       "names, ids, settings, counters or states",
	"attention_health":           "names, ids, settings, counters or states",
	"attention_prefs":            "names, ids, settings, counters or states",
	"capability_grants":          "names, ids, settings, counters or states",
	"capability_meter":           "names, ids, settings, counters or states",
	"coding_session_keys":        "names, ids, settings, counters or states",
	"comms_cursors":              "names, ids, settings, counters or states",
	"communication_channels":     "names, ids, settings, counters or states",
	"connector_credentials":      "names, ids, settings, counters or states",
	"webhook_bodies":             "names, ids, settings, counters or states",
	"connector_cursors":          "names, ids, settings, counters or states",
	"connector_health":           "names, ids, settings, counters or states",
	"connector_user_credentials": "names, ids, settings, counters or states",
	"console_roles":              "names, ids, settings, counters or states",
	"console_sessions":           "names, ids, settings, counters or states",
	"console_users":              "names, ids, settings, counters or states",
	"contacts":                   "names, ids, settings, counters or states",
	"device_pair_codes":          "names, ids, settings, counters or states",
	"device_requests":            "names, ids, settings, counters or states",
	"devices":                    "names, ids, settings, counters or states",
	"directory":                  "names, ids, settings, counters or states",
	"event_offsets":              "names, ids, settings, counters or states",
	"lane_leases":                "names, ids, settings, counters or states",
	"lane_shadow":                "names, ids, settings, counters or states",
	"locations":                  "names, ids, settings, counters or states",
	"loop_state":                 "names, ids, settings, counters or states",
	"memory_entries":             "memory's own: it is told of the deletion",
	"memory_history":             "memory's own: it is told of the deletion",
	"memory_links":               "memory's own: it is told of the deletion",
	"memory_names":               "memory's own: it is told of the deletion",
	"memory_outbox":              "memory's own: it is told of the deletion, and a row that is done has no words",
	"memory_rooms":               "memory's own: it is told of the deletion",
	"memory_said":                "ids, paths and dates of notes; no words",
	"memory_marks":               "memory's own, and only written with KARMAX_MEMORY_FACTS=mark, where memory is not told of a deletion: the words stay",
	"jev_spend":                  "names, ids, settings, counters or states",
	"work_place_keys":            "names, ids, settings, counters or states",
	"work_places":                "names, ids, settings, counters or states",
	"work_decisions":             "a job, an approval, an audit or a decision: never changed",
	"work_install":               "names, ids, settings, counters or states",
	"memory_sources":             "memory's own: it is told of the deletion",
	"memory_tellings":            "memory's own: it is told of the deletion",
	"memory_values":              "memory's own: it is told of the deletion",
	"mesh_peers":                 "names, ids, settings, counters or states",
	"message_fates":              "cleared by the fate itself, in the same transaction",
	"model_usage":                "names, ids, settings, counters or states",
	"oauth_states":               "names, ids, settings, counters or states",
	"org_members":                "names, ids, settings, counters or states",
	"org_profile":                "names, ids, settings, counters or states",
	"pageindex_nodes":            "documents, not messages",
	"pageindex_trees":            "documents, not messages",
	"people":                     "names, ids, settings, counters or states",
	"person_companies":           "names, ids, settings, counters or states",
	"person_handle_history":      "names, ids, settings, counters or states",
	"person_handles":             "names, ids, settings, counters or states",
	"person_proposals":           "names, ids, settings, counters or states",
	"push_tokens":                "names, ids, settings, counters or states",
	"reflex_verdicts":            "a verdict, no words",
	"revision_outbox":            "cleared by the fate itself, in the same transaction",
	"selfcare_rows":              "names, ids, settings, counters or states",
	"social_posts":               "the operator's own public posts",
	"turn_batches":               "names, ids, settings, counters or states",
	"turn_runs":                  "names, ids, settings, counters or states",
	"voice_spend":                "names, ids, settings, counters or states",
	"webhook_endpoints":          "names, ids, settings, counters or states",
	"work_map":                   "names, ids, settings, counters or states",
	"work_receipts":              "names, ids, settings, counters or states",
	"work_refs":                  "names, ids, settings, counters or states",
	"work_routes":                "names, ids, settings, counters or states",
}

// plainColumns are the text columns of the scrubbed tables that hold ids,
// names, addresses or states, or what KARMAX did (tool_calls), and are left alone. A new column fails the test
// below until it is here or in its table's cols.
var plainColumns = map[string]string{
	"event_log":          "event_id workspace kind agent_id",
	"agent_turns":        "id agent_id event_id event_kind status acted",
	"lane_events":        "event_id agent_id lane item status batch_id",
	"event_dead_letters": "subscriber event_id kind",
	"events":             "id kind agent_id",
	"chat_history":       "id agent_id role tool_call_id tool_calls metadata places",
	"chat_summarized":    "id agent_id summary_id role places dropped",
	"loop_triggers":      "trigger_key loop_name event_id conversation kind status owner execution",
	"waiters":            "id execution_id loop step case_id event_kind match_json circle", // circle: ids and kinds, no words
	"work_events":        "event_id item_id boundary chat audience severity how via_kind via_hash via_ref delivery place",
	"state_outbox":       "skey boundary write_id status reason",
	"work_notes":         "id boundary audience item_id event_id",
	"work_deliveries":    "id item_id event_id to_kind to_session state",
	"work_items":         "id boundary kind status owner_kind place",
}

func TestEveryTextColumnIsScrubbedOrPlain(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnsureOpsAsks(); err != nil {
		t.Fatal(err)
	}
	for _, tb := range scrubTables {
		rows, err := s.DB().Query(`SELECT name FROM pragma_table_info('` + tb.name + `') WHERE type = 'TEXT'`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				t.Fatal(err)
			}
			if c != tb.link && c != tb.event && !contains(tb.cols, c) && !contains(strings.Fields(plainColumns[tb.name]), c) {
				t.Errorf("%s.%s: may it hold a message's words? Put it in the table's cols, or in plainColumns", tb.name, c)
			}
		}
		rows.Close()
	}
}

func TestEveryTableIsScrubbedOrSaysWhyNot(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	in := map[string]bool{}
	for _, tb := range scrubTables {
		in[tb.name] = true
	}
	rows, err := s.DB().Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		if !in[n] && notScrubbed[n] == "" {
			t.Errorf("%s: may it hold a message's words? Put it in scrubTables, or say in notScrubbed why not", n)
		}
	}
}

// fillTable puts one row in a table with text in every text column, and
// returns the row's rowid. Columns named in set get that value.
func fillTable(t *testing.T, s *Store, table, text string, set map[string]string) int64 {
	t.Helper()
	rows, err := s.DB().Query(`PRAGMA table_info("` + table + `")`)
	if err != nil {
		t.Fatal(err)
	}
	var cols, marks []string
	var args []any
	for rows.Next() {
		var id, notNull, pk int
		var name, kind string
		var def any
		if err := rows.Scan(&id, &name, &kind, &notNull, &def, &pk); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(kind, "INT") && pk == 1 {
			continue // numbered by the database
		}
		var v any = text
		switch {
		case set[name] != "":
			v = set[name]
		case strings.HasPrefix(kind, "INT") || kind == "REAL":
			v = 1
		case kind == "DATETIME":
			v = time.Now().UTC().Format("2006-01-02 15:04:05")
		}
		cols, marks, args = append(cols, `"`+name+`"`), append(marks, "?"), append(args, v)
	}
	rows.Close()
	res, err := s.DB().Exec(`INSERT INTO "`+table+`" (`+strings.Join(cols, ", ")+`) VALUES (`+strings.Join(marks, ", ")+`)`, args...)
	if err != nil {
		t.Fatalf("%s: %v", table, err)
	}
	n, _ := res.LastInsertId()
	return n
}

// dump is every row of every table but those named, as text.
func dump(t *testing.T, s *Store, tables []string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, n := range tables {
		rows, err := s.DB().Query(`SELECT * FROM "` + n + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out[n] += fmt.Sprintln(vals...)
		}
		rows.Close()
	}
	return out
}

func allTables(t *testing.T, s *Store) (out []string) {
	t.Helper()
	if err := s.EnsureOpsAsks(); err != nil { // made on first use
		t.Fatal(err)
	}
	rows, err := s.DB().Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND sql NOT LIKE '%VIRTUAL%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

// The same 200 characters stand in every table, written by somebody else. A
// stranger who sent them too and deletes their message changes none of it.
func TestAStrangersDeletionChangesNoRowOfAnybodyElse(t *testing.T) {
	s := reviewStore(t)
	words := strings.Repeat("pay the invoice of the 9th to the usual account, ", 5)[:199] + "."
	tables := allTables(t, s)
	for _, n := range tables {
		fillTable(t, s, n, words, nil)
	}
	before := dump(t, s, tables)

	const id = "comms:wa:m9"
	event := `{"channel_id":"stranger@example","content":"` + words + `"}`
	own := fillTable(t, s, "event_log", "x", map[string]string{"event_id": id, "payload": event})
	turn := fillTable(t, s, "chat_history", "x", map[string]string{"turn_id": id, "content": "they wrote: " + words})
	if err := s.ScrubWords(Scrub{Chat: "stranger@example", EventIDs: []string{id}, Words: []string{words}, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := reviewText(t, s, `SELECT payload FROM event_log WHERE event_id = '`+id+`'`); strings.Contains(got, "invoice") {
		t.Errorf("the stranger's own event holds %q", got)
	}
	if got := reviewText(t, s, `SELECT content FROM chat_history WHERE turn_id = '`+id+`'`); got != "they wrote: (deleted)" {
		t.Errorf("the turn that read it holds %q", got)
	}
	if _, err := s.DB().Exec(`DELETE FROM event_log WHERE rowid = ?`, own); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`DELETE FROM chat_history WHERE rowid = ?`, turn); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`DELETE FROM kv_memory WHERE grp = ? AND key = 'x'`, chatScrubbedGroup); err != nil { // the mark of the turn's own agent
		t.Fatal(err)
	}
	after := dump(t, s, tables)
	for _, n := range tables {
		if before[n] != after[n] {
			t.Errorf("%s was changed by a stranger's deletion:\n%s\nwas\n%s", n, after[n], before[n])
		}
	}
}

// Every row linked to the message loses its words, by whichever link.
func TestLinkedRowsLoseTheWords(t *testing.T) {
	s := reviewStore(t)
	const word, id = "the \"blue\" kestrel\nlands at 4321 <noon>", "comms:a:m1"
	allTables(t, s)
	event, _ := json.Marshal(map[string]string{"channel_id": "C1", "content": word})
	link := map[scrubLink]string{linkEvent: id, linkTurn: "batch-1", linkItem: "item-1", linkState: "acme/item/item-1"}
	for i, tb := range scrubTables {
		set := map[string]string{tb.link: link[tb.to]}
		if tb.event != "" {
			set[tb.event] = string(event)
		}
		for _, c := range tb.cols {
			set[c] = "he wrote: " + spellings(word)[i%len(spellings(word))] + " and more"
		}
		switch tb.name {
		case "lane_events":
			set["batch_id"] = "batch-1"
		case "work_events":
			set["item_id"], set["how"] = "item-1", "new"
		case "work_items":
			set["boundary"] = "acme"
		}
		fillTable(t, s, tb.name, "x", set)
	}
	if err := s.ScrubWords(Scrub{Chat: "C1", EventIDs: []string{id}, Words: []string{word}, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, tb := range scrubTables {
		for _, c := range tb.cols {
			if got := reviewText(t, s, `SELECT `+c+` FROM `+tb.name); got != "he wrote: (deleted) and more" {
				t.Errorf("%s.%s holds %q", tb.name, c, got)
			}
		}
		if tb.event != "" {
			if got := reviewText(t, s, `SELECT `+tb.event+` FROM `+tb.name); strings.Contains(got, "kestrel") {
				t.Errorf("%s.%s holds %q", tb.name, tb.event, got)
			}
		}
	}
}

func TestADeletionTakesOnlyItsOwnWords(t *testing.T) {
	long := "a long message that goes on for quite some time and is cut in a preview somewhere"
	for _, c := range []struct{ text, words, want string }{
		{"token ok in C1", "ok", "token (deleted) in C1"},
		{"token ok", "ok", "token (deleted)"},
		{"see you at 10", "see you at 10", "(deleted)"},
		{"C1: unbroken", "broken", "C1: unbroken"}, // whole words only
		{`{"chat":"C1","channel_type":"whatsapp","text":"whatsapp"}`, "whatsapp", `{"channel_type":"whatsapp","chat":"C1","text":"(deleted)"}`},
		{`{"channel":"whatsapp"}`, "whatsapp", `{"channel":"whatsapp"}`},
		{`{"chat":"C1","raw":"{\"text\":\"a\\nok\"}"}`, "ok", `{"chat":"C1","raw":"{\"text\":\"a\\n(deleted)\"}"}`},
		{`C1 said {"x":"a\nok"}`, "ok", `C1 said {"x":"a\n(deleted)"}`},
		{"said " + long[:60] + "… done", long, "said (deleted)… done"},
		{"said " + long[:60] + " but ends in other words", long, "said " + long[:60] + " but ends in other words"},
		{long[:60], long, "(deleted)"},
		{"said " + long + " done", long, "said (deleted) done"},
		{"the code is kx7741qz", "kx7741qz", "the code is (deleted)"},
		{"C1 हाँ जी नमस्ते दोस्त", "नमस्ते", "C1 हाँ जी (deleted) दोस्त"},
	} {
		if got := (&Scrub{Chat: "C1", Words: []string{c.words}}).clean(c.text); got != c.want {
			t.Errorf("%q without %q is %q, want %q", c.text, c.words, got, c.want)
		}
	}
}
