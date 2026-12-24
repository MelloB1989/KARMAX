package store

import (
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
	"attention_conditions":       "names, ids, settings, counters or states",
	"attention_health":           "names, ids, settings, counters or states",
	"attention_prefs":            "names, ids, settings, counters or states",
	"capability_grants":          "names, ids, settings, counters or states",
	"capability_meter":           "names, ids, settings, counters or states",
	"coding_session_keys":        "names, ids, settings, counters or states",
	"comms_cursors":              "names, ids, settings, counters or states",
	"communication_channels":     "names, ids, settings, counters or states",
	"connector_credentials":      "names, ids, settings, counters or states",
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
	"memory_outbox":              "memory's own: it is told of the deletion",
	"memory_rooms":               "memory's own: it is told of the deletion",
	"memory_said":                "ids, paths and dates of notes; no words",
	"memory_marks":               "memory's own, and only written with KARMAX_MEMORY_FACTS=mark, where memory is not told of a deletion: the words stay",
	"jev_spend":                  "names, ids, settings, counters or states",
	"work_place_keys":            "names, ids, settings, counters or states",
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
	"voice_spend":                "names, ids, settings, counters or states",
	"webhook_endpoints":          "names, ids, settings, counters or states",
	"work_map":                   "names, ids, settings, counters or states",
	"work_receipts":              "names, ids, settings, counters or states",
	"work_refs":                  "names, ids, settings, counters or states",
	"work_routes":                "names, ids, settings, counters or states",
}

// plainColumns are the text columns of the scrubbed tables that hold ids,
// names, addresses or states and are left alone. A new column fails the test
// below until it is here or in its table's cols.
var plainColumns = map[string]string{
	"event_log":          "event_id workspace kind agent_id",
	"agent_turns":        "id agent_id event_id event_kind status",
	"lane_events":        "event_id agent_id lane item status batch_id",
	"event_dead_letters": "subscriber event_id kind",
	"events":             "id kind agent_id",
	"chat_history":       "id agent_id role tool_call_id",
	"app_messages":       "id agent_id role",
	"notifications":      "id agent_id kind",
	"attention_items":    "id level source type subjects thread status flush_key",
	"ops_asks":           "id code kind requester ref callback_url callback_token state decision decided_by decided_via deliveries_json",
	"case_events":        "id case_id kind actor",
	"tasks":              "id agent_id status session_key workdir channel_id target request_id",
	"reviews":            "id namespace target_kind target_id dedup_key status",
	"deliveries":         "delivery_key channel_id target file_path status",
	"turn_sends":         "id batch_id channel_id chat thread status",
	"chat_summaries":     "chat_jid chat_name status",
	"agent_snapshots":    "id name status def_json",
	"channel_messages":   "id channel_id channel_type sender_id sender_name direction reply_to_id metadata",
	"attention_flushes":  "flush_key week status",
	"subagent_runs":      "id parent_id child_id status",
	"loop_steps":         "execution_id loop name",
	"loop_triggers":      "trigger_key loop_name event_id conversation kind status owner",
	"timers":             "id workspace kind agent_id loop",
	"waiters":            "id execution_id loop step case_id event_kind",
	"webhook_events":     "id route method headers",
	"webhook_deliveries": "id endpoint source status",
	"outreach_ledger":    "id campaign channel target state",
	"proposals":          "id agent_id kind status decided_by floor raised_hash raised_by agreed_hash run_state",
	"sandbox_runs":       "id case_id driver container_id image status repo branch",
	"coding_sessions":    "id tool_type session_id status agent_id",
	"audit_events":       "id actor_kind actor_id agent case_id recipe step verb target decision",
	"work_events":        "event_id item_id boundary chat audience what severity how via_kind via_hash via_ref delivery place",
	"state_outbox":       "skey boundary write_id status reason",
	"lane_state":         "agent_id name",
	"work_notes":         "id boundary audience item_id event_id",
	"work_places":        "place boundary kind",
	"work_decisions":     "event_id bus_id boundary chat msg_id how",
	"work_deliveries":    "id item_id event_id to_kind to_session state",
	"work_items":         "id boundary kind status owner_kind place",
	"work_sessions":      "id boundary",
	"scheduled_jobs":     "id name cron agent_id",
	"cases":              "id org agent ckey state namespace thread_channel thread_ts",
	"device_actions":     "id agent_id kind status",
	"mesh_messages":      "id peer_id peer_name kind direction via origin",
	"attention_pages":    "id item_id source type subjects level",
	"loop_runs":          "id loop trigger_kind status",
	"kv_memory":          "grp key",
	"harness_sessions":   "key harness_session_id kind model state workdir",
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
			if !contains(tb.cols, c) && !contains(strings.Fields(plainColumns[tb.name]), c) {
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

func TestWordsAreTakenOutOfEveryTable(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnsureOpsAsks(); err != nil {
		t.Fatal(err)
	}
	const word = "the \"blue\" kestrel\nlands at 4321 <noon>"
	for i, tb := range scrubTables {
		// Every NOT NULL column gets something, every scrubbed one the words.
		rows, err := s.DB().Query(`PRAGMA table_info(` + tb.name + `)`)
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
			var v any = fmt.Sprint(tb.name, i)
			switch {
			case contains(tb.cols, name):
				v = "he wrote: " + spellings(word)[i%len(spellings(word))] + " and more"
			case name == "direction":
				v = "outbound"
			case strings.HasPrefix(kind, "INT") && pk == 1:
				v = i + 1
			case strings.HasPrefix(kind, "INT") || kind == "REAL":
				v = 1
			case kind == "DATETIME":
				v = time.Now().UTC().Format("2006-01-02 15:04:05")
			}
			cols, marks, args = append(cols, name), append(marks, "?"), append(args, v)
		}
		rows.Close()
		if _, err := s.DB().Exec(`INSERT INTO `+tb.name+` (`+strings.Join(cols, ", ")+`) VALUES (`+strings.Join(marks, ", ")+`)`, args...); err != nil {
			t.Fatalf("%s: %v", tb.name, err)
		}
	}
	if err := s.ScrubWords(Scrub{Chat: "C1", Words: []string{word}, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, tb := range scrubTables {
		for _, c := range tb.cols {
			var got string
			if err := s.DB().QueryRow(`SELECT ` + c + ` FROM ` + tb.name).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != "he wrote: (deleted) and more" {
				t.Errorf("%s.%s holds %q", tb.name, c, got)
			}
		}
	}
}

func TestADeletionTakesOnlyItsOwnWords(t *testing.T) {
	long := "a long message that goes on for quite some time and is cut in a preview somewhere"
	for _, c := range []struct{ text, words, want string }{
		{"token ok in C1", "ok", "token (deleted) in C1"},
		{"token ok", "ok", "token ok"}, // names neither the chat nor the event
		{"see you at 10", "see you at 10", "see you at 10"},
		{"C1: unbroken", "broken", "C1: unbroken"}, // whole words only
		{`{"chat":"C1","channel_type":"whatsapp","text":"whatsapp"}`, "whatsapp", `{"channel_type":"whatsapp","chat":"C1","text":"(deleted)"}`},
		{`{"channel":"whatsapp"}`, "whatsapp", `{"channel":"whatsapp"}`},
		{`{"chat":"C1","raw":"{\"text\":\"a\\nok\"}"}`, "ok", `{"chat":"C1","raw":"{\"text\":\"a\\n(deleted)\"}"}`},
		{`C1 said {"x":"a\nok"}`, "ok", `C1 said {"x":"a\n(deleted)"}`},
		{"said " + long[:60] + "… done", long, "said (deleted)… done"},
		{"said " + long + " done", long, "said (deleted) done"},
		{"the code is kx7741qz", "kx7741qz", "the code is (deleted)"},
		{"C1 हाँ जी नमस्ते दोस्त", "नमस्ते", "C1 हाँ जी (deleted) दोस्त"},
	} {
		if got := (&Scrub{Chat: "C1", Words: []string{c.words}}).clean(c.text); got != c.want {
			t.Errorf("%q without %q is %q, want %q", c.text, c.words, got, c.want)
		}
	}
}
