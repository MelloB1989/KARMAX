package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// importHome is an install of its own, with an operator configured.
type importHome struct {
	t   *testing.T
	dir string
}

func newImportHome(t *testing.T) importHome {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("KARMAX_DATA_DIR", dir)
	t.Setenv("KARMAX_DB_URL", filepath.Join(dir, "t.db"))
	t.Setenv("KARMAX_OPERATOR_NAME", "Ram Verma")
	t.Setenv("KARMAX_LOOP_WA_MONITOR_OPERATOR_NAME", "")
	t.Setenv("KARMAX_GOOGLE_ACCOUNT", "ram@example.com")
	t.Setenv("KARMAX_GITHUB_SCOPE", "ram-codes=*")
	t.Setenv("KARMAX_GITHUB_OWN_ONLY", "")
	t.Setenv("WHATSAPP_OPERATOR_CHATS", "+1 555 000 0001")
	t.Setenv("WHATSAPP_TARGET", "")
	t.Setenv("HOME", dir)
	daemonSays(t, `{"memory_people_dirs":"off"}`)
	linkedAre(t, []string{"15550000099:4@s.whatsapp.net", "888000222:4@lid"}, nil)
	old := cfgPath
	cfgPath = filepath.Join(dir, "karmax.yaml")
	t.Cleanup(func() { cfgPath = old })
	mustWriteConfig(t, cfgPath)
	h := importHome{t, dir}
	h.store(func(*store.Store) {}) // as an install that has run has it
	return h
}

// daemonSays is a KARMAX that answers with this health report; none runs when
// it is empty.
func daemonSays(t *testing.T, health string) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/loops/health" {
			t.Errorf("asked for %s", r.URL.Path)
		}
		fmt.Fprint(w, health)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KARMAX_API_URL", srv.URL)
	if health == "" {
		srv.Close()
	}
}

// linkedAre is what the WhatsApp bridges say, so that no test asks a real one.
func linkedAre(t *testing.T, ids, silent []string) {
	old := linkedWhatsApp
	linkedWhatsApp = func(context.Context) ([]string, []string) { return ids, silent }
	t.Cleanup(func() { linkedWhatsApp = old })
}

func (h importHome) store(do func(s *store.Store)) {
	h.t.Helper()
	s, err := store.New(filepath.Join(h.dir, "t.db"), zap.NewNop())
	if err != nil {
		h.t.Fatal(err)
	}
	defer s.Close()
	do(s)
}

func (h importHome) file(lines ...string) string {
	h.t.Helper()
	p := filepath.Join(h.t.TempDir(), "people.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h importHome) try(args ...string) (string, error) {
	cmd := memoryPeopleImportCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func (h importHome) run(want string, args ...string) string {
	h.t.Helper()
	out, err := h.try(args...)
	if err != nil || !strings.Contains(out, want) {
		h.t.Fatalf("%v: %v\n%s\nwant %q", args, err, out, want)
	}
	return out
}

// rows is every row of every table, in order.
func (h importHome) rows() string {
	h.t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(h.dir, "t.db"))
	if err != nil {
		h.t.Fatal(err)
	}
	defer db.Close()
	names := func(q string) (out []string) {
		rows, err := db.Query(q)
		if err != nil {
			h.t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				h.t.Fatal(err)
			}
			out = append(out, n)
		}
		return out
	}
	var all []string
	for _, table := range names(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`) {
		var cols []string
		for _, c := range names(`SELECT name FROM pragma_table_info('` + table + `')`) {
			cols = append(cols, `quote("`+c+`")`)
		}
		for _, r := range names(`SELECT ` + strings.Join(cols, ` || ',' || `) + ` FROM "` + table + `"`) {
			all = append(all, table+": "+r)
		}
	}
	slices.Sort(all)
	return strings.Join(all, "\n")
}

const (
	omarLine = `{"slug":"omar-haddad","name":"Omar Haddad","aliases":["Omar H"],"handles":[{"channel":"whatsapp","account":"","id":"15550100001@s.whatsapp.net"}],"companies":["Acme"],"sure":true}`
	ashaLine = `{"slug":"asha-iyer","name":"Asha Iyer","aliases":["Ash"],"handles":[{"channel":"slack","account":"T1","id":"U0100001"},{"channel":"email","id":"asha@example.com"}],"companies":["Acme","Initech"],"sure":true}`
)

func TestAnImportIsDryFirstThenOnceThenUndone(t *testing.T) {
	h := newImportHome(t)
	f := h.file(omarLine, ashaLine)
	h.run("2 new people", f) // before the first person is ever made
	h.store(func(s *store.Store) {
		p, err := s.CreatePerson(store.Person{Name: "Omar Haddad", Role: "colleague", Companies: []string{"Globex"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.LinkHandle(store.PersonHandle{Channel: "whatsapp", ID: "15550100001", PersonID: p.ID, Verified: "operator"}); err != nil {
			t.Fatal(err)
		}
	})
	before := h.rows()

	out := h.run("1 new people, 1 known who get more, 0 known with nothing to add, 0 refused", f)
	if !strings.Contains(out, "Nothing was changed") || h.rows() != before {
		t.Fatalf("a dry run changed something\n%s", out)
	}
	if _, err := os.Stat(f + ".undo"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a dry run wrote an undo file")
	}

	if out = h.run("no restart", f, "--apply", "--companies"); strings.Contains(out, "Nothing was changed") {
		t.Fatal(out)
	}
	info, err := os.Stat(f + ".undo")
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("undo file: %v %v", info, err)
	}
	h.store(func(s *store.Store) {
		omar, ok, err := s.PersonBySlug("omar-haddad")
		if err != nil || !ok || omar.Role != "colleague" || !slices.Equal(omar.Companies, []string{"Acme", "Globex"}) {
			t.Fatalf("somebody known was not only added to: %+v %v", omar, err)
		}
		asha, ok, err := s.PersonBySlug("asha-iyer")
		if err != nil || !ok || asha.Role != string(identity.RoleOutsider) || asha.Member != "" {
			t.Fatalf("somebody new: %+v %v", asha, err)
		}
	})

	once := h.rows()
	h.run("There was nothing to add", f, "--apply", "--companies")
	if h.rows() != once {
		t.Fatal("a second import changed something")
	}

	h.run("1 go, 1 stay", "--undo", f+".undo")
	if h.rows() != once {
		t.Fatal("an undo without --apply changed something")
	}
	h.run("1 go, 1 stay", "--undo", f+".undo", "--apply")
	if got := h.rows(); got != before {
		t.Fatalf("not where it began:\n%s\n--- was\n%s", got, before)
	}
	h.run("1 stay, 1 are gone already. Taken away: 0 handles, 0 aliases, 0 companies", "--undo", f+".undo", "--apply")
	if h.rows() != before {
		t.Fatal("a second undo changed something")
	}
}

func TestAnUndoFileIsNeverOverwritten(t *testing.T) {
	h := newImportHome(t)
	f := h.file(omarLine)
	if err := os.WriteFile(f+".undo", []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.run("1 new people", f)
	before := h.rows()
	if out, err := h.try(f, "--apply"); err == nil || !strings.Contains(err.Error(), "is there already") {
		t.Fatalf("%v\n%s", err, out)
	}
	raw, _ := os.ReadFile(f + ".undo")
	h.store(func(s *store.Store) {
		if all, err := s.ListPeople(); err != nil || len(all) != 0 {
			t.Fatalf("%v %v", all, err)
		}
	})
	if string(raw) != "mine\n" || before != h.rows() {
		t.Fatalf("overwritten, or somebody was added: %q", raw)
	}
}

func TestAnImportFileIsReadStrictly(t *testing.T) {
	h := newImportHome(t)
	for _, bad := range []string{
		`{"slug":"zoya-khan","name":"Zoya Khan","role":"operator","sure":true}`,
		`{"slug":"zoya-khan","name":"Zoya Khan","handles":[{"channel":"slack","id":"U1","who":"x"}],"sure":true}`,
		`{"slug":"zoya-khan"} {"slug":"b"}`,
		`not json`,
	} {
		f := h.file(omarLine, "", bad)
		for _, args := range [][]string{{f}, {f, "--apply"}} {
			if _, err := h.try(args...); err == nil || !strings.Contains(err.Error(), "line 3") {
				t.Fatalf("%s: %v", bad, err)
			}
		}
	}
	h.store(func(s *store.Store) {
		if all, err := s.ListPeople(); err != nil || len(all) != 0 {
			t.Fatalf("%v %v", all, err)
		}
	})
	h.run("0 new people, 0 known who get more, 0 known with nothing to add, 0 refused, 2 not sure",
		h.file(strings.Replace(omarLine, "true", "false", 1), `{"slug":"zoya-khan","name":"Zoya Khan"}`), "--apply")
}

// line is one with a name, a slug made of it, and the rest as JSON.
func line(name, rest string) string {
	if rest != "" {
		rest = "," + rest
	}
	return fmt.Sprintf(`{"slug":%q,"name":%q,"sure":true%s}`, store.PlainSlug(name), name, rest)
}

func TestWhatCouldBeSomebodyElsesIsRefused(t *testing.T) {
	h := newImportHome(t)
	h.store(func(s *store.Store) {
		add := func(name, role string, aliases []string, hs ...store.PersonHandle) string {
			p, err := s.CreatePerson(store.Person{Name: name, Role: role})
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range aliases {
				if err := s.AddPersonAlias(p.ID, a); err != nil {
					t.Fatal(err)
				}
			}
			for _, x := range hs {
				x.PersonID = p.ID
				if err := s.LinkHandle(x); err != nil {
					t.Fatal(err)
				}
			}
			return p.ID
		}
		add("Ramesh V", "operator", []string{"Boss Man"}, store.PersonHandle{Channel: "telegram", ID: "555010077"})
		priya := add("Priya Raman", "outsider", []string{"Pia Raman", "Priya didi"},
			store.PersonHandle{Channel: "whatsapp", ID: "15550100010"}, store.PersonHandle{Channel: "slack", Account: "T1", ID: "U0100010"},
			store.PersonHandle{Channel: "email", ID: "priya@example.com"}, store.PersonHandle{Channel: "github", ID: "old-priya"})
		add("Lena Fox", "outsider", nil, store.PersonHandle{Channel: "slack", ID: "U0100030"})
		if _, err := s.GivePersonSlug(priya, "zoya-khan"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UnlinkHandle("github", "", "old-priya", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := s.KVSet(identity.AliasGroup, "777000111@lid", "15550000001", 0); err != nil {
			t.Fatal(err)
		}
	})
	handle := func(channel, account, id string) string {
		return fmt.Sprintf(`"handles":[{"channel":%q,"account":%q,"id":%q}]`, channel, account, id)
	}
	n := line("Nora Quinn", "")
	for _, c := range []struct{ name, want, line string }{
		{"a handle of somebody else", "belongs to somebody else", line("Nora Quinn", handle("whatsapp", "", "+1 555 010 0010"))},
		{"their number as a phone", "belongs to somebody else", line("Nora Quinn", handle("phone", "", "15550100010"))},
		{"their email on chat", "belongs to somebody else", line("Nora Quinn", handle("gchat", "a", "Priya@example.com"))},
		{"their login on every account", "belongs to somebody else", line("Priya Raman", handle("slack", "", "U0100010")+`,"slug":"nora"`)},
		{"a handle of somebody of another name", "who has another name", line("Nora Quinn", handle("slack", "", "U0100030"))},
		{"a handle taken away before", "was taken away", line("Nora Quinn", handle("github", "", "@old-priya"))},
		{"a group", "is a conversation", line("Nora Quinn", handle("whatsapp", "", "1203630000@g.us"))},
		{"a name of somebody else", "is the name of somebody else", line("Priya Raman", "")},
		{"an alias of somebody else as a name", "is the name of somebody else", line("Pia Raman", "")},
		{"a name as an alias", "is the name of somebody else", line("Nora Quinn", `"aliases":["priya  RAMAN"]`)},
		{"the same with another honorific", "is the name of somebody else", line("Nora Quinn", `"aliases":["Priya ji"]`)},
		{"a slug of another", "is taken by somebody of another name", line("Zoya Khan", "")},
		{"no slug", "no slug", `{"name":"Nora Quinn","sure":true}`},
		{"no plain slug", "can be no folder", `{"slug":"Nora Quinn","name":"Nora Quinn","sure":true}`},
		{"a slug that is a number", "can be no folder", `{"slug":"15550100099","name":"Nora Quinn","sure":true}`},
		{"no name", "no name", `{"slug":"nora","sure":true}`},
		{"the operator's folder", "is the operator's", `{"slug":"operator","name":"Nora Quinn","sure":true}`},
		{"the operator's configured name", "operator's name or login", line("Ram Verma", "")},
		{"the operator's name in the directory", "operator's name or login", line("Nora Quinn", `"aliases":["Boss Man"]`)},
		{"the operator with an honorific", "operator's name or login", line("Nora Quinn", `"aliases":["Ram Verma ji"]`)},
		{"the operator's GitHub login", "operator's name or login", line("Nora Quinn", `"aliases":["ram-codes"]`)},
		{"the operator's number", "is the operator's", line("Nora Quinn", handle("whatsapp", "", "15550000001@s.whatsapp.net"))},
		{"the operator's number as a phone", "is the operator's", line("Nora Quinn", handle("phone", "", "+15550000001"))},
		{"the operator's learned id", "is the operator's", line("Nora Quinn", handle("whatsapp", "", "777000111@lid"))},
		{"the operator's email", "login of the operator", line("Nora Quinn", handle("email", "", "ram@example.com"))},
		{"the operator's login", "login of the operator", line("Nora Quinn", handle("github", "", "ram-codes"))},
		{"the operator's linked handle", "is a login of the operator", line("Nora Quinn", handle("telegram", "", "555010077"))},
		{"only the operator's first name", "only the operator's first name", line("Ram", "")},
		{"the same with an honorific", "only the operator's first name", line("Ram ji", "")},
		{"KARMAX's own number", "KARMAX itself is linked to", line("Nora Quinn", handle("phone", "", "+1 555 000 0099"))},
		{"KARMAX's own @lid", "KARMAX itself is linked to", line("Nora Quinn", handle("whatsapp", "", "888000222@lid"))},
		{"KARMAX's own @lid without its server", "KARMAX itself is linked to", line("Nora Quinn", handle("whatsapp", "", "888000222"))},
		{"a shared address", "is a shared address", line("Nora Quinn", handle("email", "", "Info@example.com"))},
		{"a robot's address", "is a shared address", line("Nora Quinn", handle("email", "", "no-reply+7@example.com"))},
		{"a department's address", "is a shared address", line("Nora Quinn", handle("email", "", "hr-india@example.com"))},
		{"a team called by its address", "is a shared address", line("Support Team", handle("email", "", "support.team@example.com"))},
		{"a shared address on chat", "is a shared address", line("Nora Quinn", handle("gchat", "a", "team@example.com"))},
		{"a Google group", "is a shared address", line("Nora Quinn", handle("email", "", "nora@googlegroups.com"))},
		{"a WhatsApp channel", "is a WhatsApp channel", line("Nora Quinn", handle("whatsapp", "", "15550100066@newsletter"))},
		{"a WhatsApp status", "broadcast or status", line("Nora Quinn", handle("whatsapp", "", "status@broadcast"))},
		{"a WhatsApp broadcast", "broadcast or status", line("Nora Quinn", handle("whatsapp", "", "15550100066@broadcast"))},
		{"another WhatsApp server", "no person's WhatsApp id", line("Nora Quinn", handle("whatsapp", "", "15550100066@bot"))},
		{"a handle on two lines", "in the file twice, also on line 2", line("Nora Quinn", handle("phone", "", "15550100055")) + "\n" + line("Quentin Moss", handle("whatsapp", "", "15550100055"))},
		{"a handle twice on a line", "in the file twice", line("Nora Quinn", `"handles":[{"channel":"slack","id":"U9"},{"channel":"slack","id":"U9"}]`)},
		{"a handle on a line that is not sure", "in the file twice", line("Nora Quinn", handle("slack", "T1", "U9")) + "\n" +
			strings.Replace(line("Quentin Moss", handle("slack", "", "U9")), "true", "false", 1)},
		{"a name on two lines", "is a name on line 2 too", n + "\n" + line("Quentin Moss", `"aliases":["Nora Quinn"]`)},
		{"a slug on two lines", "has the slug nora-quinn too", n + "\n" + `{"slug":"nora-quinn","name":"Quentin Moss","sure":true}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			before, f := h.rows(), h.file(c.line)
			out, err := h.try(f, "--apply")
			if err != nil || !strings.Contains(out, c.want) || !strings.Contains(out, "0 new people, 0 known who get more") && !strings.Contains(c.line, "\n") {
				t.Fatalf("%v\n%s\nwant %q", err, out, c.want)
			}
			if h.rows() != before {
				t.Fatalf("something was added\n%s", out)
			}
		})
	}
}

func TestAFirstNameIsAnAliasOnlyWhenNobodyElseHasIt(t *testing.T) {
	h := newImportHome(t)
	h.store(func(s *store.Store) {
		if _, err := s.CreatePerson(store.Person{Name: "Priya Raman", Role: "outsider"}); err != nil {
			t.Fatal(err)
		}
	})
	out := h.run("5 new people", h.file(
		line("Omar Haddad", `"aliases":["Omar","Haddu"]`),
		line("Omar Siddiqui", ""),
		line("Pri Shah", `"aliases":["Priya"]`),
		line("Quentin Moss", `"aliases":["Ram"]`),
		line("Zoya Khan", `"aliases":["Zoya"]`)), "--apply")
	for _, want := range []string{`line 1 (omar-haddad) without the alias "Omar"`, `line 3 (pri-shah) without the alias "Priya"`,
		`line 4 (quentin-moss) without the alias "Ram"`} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	h.store(func(s *store.Store) {
		got, err := s.PersonAliasKeys()
		if err != nil || len(got) != 2 || len(got["haddu"]) != 1 || len(got["zoya"]) != 1 {
			t.Fatalf("%v %v", got, err)
		}
	})
}

func TestAnUndoLeavesWhatCameSince(t *testing.T) {
	h := newImportHome(t)
	f := h.file(omarLine, ashaLine, line("Zoya Khan", `"handles":[{"channel":"slack","id":"U0100020"}]`),
		line("Nora Quinn", `"handles":[{"channel":"slack","id":"U0100021"}]`), line("Quentin Moss", `"handles":[{"channel":"telegram","id":"555010088"}]`))
	h.run("5 new people", f, "--apply", "--companies")
	var quentin string
	h.store(func(s *store.Store) {
		who := func(slug string) string {
			p, ok, err := s.PersonBySlug(slug)
			if err != nil || !ok {
				t.Fatal(slug, ok, err)
			}
			return p.ID
		}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(s.AddPersonAlias(who("omar-haddad"), "Omar the Baker"))
		// Her login was unlinked and linked again by hand: it is no longer the import's.
		_, err := s.UnlinkHandle("email", "", "asha@example.com", time.Now())
		must(err)
		must(s.LinkHandle(store.PersonHandle{Channel: "email", ID: "asha@example.com", PersonID: who("asha-iyer"), Verified: "operator"}))
		must(s.AliasMemoryPath("facts/people/zoya.md", "facts/people/zoya-khan/facts.md", time.Now()))
		quentin = who("quentin-moss")
		must(s.SetPersonRole(quentin, "operator"))
	})
	out := h.run("1 go, 4 stay", "--undo", f+".undo", "--apply")
	for _, want := range []string{"Omar Haddad", "another name", "Asha Iyer", "a handle was linked", "Zoya Khan", "notes were filed", "is the operator now"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	h.store(func(s *store.Store) {
		omar, ok, err := s.PersonBySlug("omar-haddad")
		if err != nil || !ok || len(omar.Companies) != 0 {
			t.Fatalf("%+v %v %v", omar, ok, err)
		}
		if names, err := s.PersonAliases(omar.ID); err != nil || !slices.Equal(names, []string{"Omar the Baker"}) {
			t.Fatalf("%v %v", names, err)
		}
		if _, linked, err := s.HandleOwner("email", "", "asha@example.com"); err != nil || !linked {
			t.Fatalf("a handle linked by hand went: %v", err)
		}
		if _, linked, err := s.HandleOwner("slack", "T1", "U0100001"); err != nil || linked {
			t.Fatalf("a handle of the import stays: %v", err)
		}
		if hs, err := s.PersonHandles(quentin); err != nil || len(hs) != 1 {
			t.Fatalf("the operator lost a handle: %v %v", hs, err)
		}
	})
}

func TestTheImportedAreNeverTheOperator(t *testing.T) {
	h := newImportHome(t)
	h.run("2 new people", h.file(omarLine, ashaLine), "--apply")
	h.store(func(s *store.Store) {
		dir := identity.New("Ram Verma", []string{"15550000001"})
		for _, mode := range []identity.Mode{identity.ModeOff, identity.ModeShadow, identity.ModeOn} {
			people, err := identity.NewPeople(mode, dir, s, zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			for _, from := range []identity.Sender{{Channel: "whatsapp", ID: "15550100001@s.whatsapp.net"}, {Channel: "slack", Account: "T1", ID: "U0100001"}} {
				if who, err := people.Resolve(from); err != nil || !who.Known || people.IsOperator(from) || people.FromOperator(from, false) {
					t.Fatalf("mode %v: %+v %v", mode, who, err)
				}
			}
			if !people.IsOperator(identity.Sender{Channel: "whatsapp", ID: "15550000001"}) {
				t.Fatal("the operator is locked out")
			}
		}
	})
}

func TestTwoHundredPeopleAreImportedAtOnce(t *testing.T) {
	h := newImportHome(t)
	var lines []string
	for i := range 200 {
		word := string([]rune{'a' + rune(i/26), 'a' + rune(i%26)})
		lines = append(lines, line("Per"+word+" Son"+word, fmt.Sprintf(
			`"aliases":["P%s Son"],"companies":["Acme"],"handles":[{"channel":"whatsapp","id":"1555020%04d"},{"channel":"slack","account":"T1","id":"U02%05d"}]`, word, i, i)))
	}
	f, before := h.file(lines...), ""
	h.store(func(s *store.Store) {
		if _, err := s.ListPeople(); err != nil {
			t.Fatal(err)
		}
	})
	before = h.rows()
	began := time.Now()
	h.run("200 new people", f, "--apply", "--companies")
	took := time.Since(began)
	t.Logf("200 people in %v", took)
	if took > 2*time.Second {
		t.Fatalf("200 people took %v", took)
	}
	h.run("200 go", "--undo", f+".undo", "--apply")
	if h.rows() != before {
		t.Fatal("not where it began")
	}
}

func TestAnAddressWithTheirNameInItIsTheirs(t *testing.T) {
	for address, name := range map[string]string{"steve.jobs@example.com": "Steve Jobs", "asha.mail@example.com": "Asha Iyer",
		"nora@example.com": "Nora Quinn", "teamer@example.com": "Nora Quinn"} {
		if sharedAddress(address, name) {
			t.Errorf("%s is refused for %s", address, name)
		}
	}
}

func TestCompaniesAreTakenOnlyWhenAsked(t *testing.T) {
	h := newImportHome(t)
	f := h.file(omarLine, ashaLine)
	h.run("3 companies are left out: --companies takes them too", f)
	h.run("They bring 3 handles, 2 aliases and 0 companies", f, "--apply")
	companies := func() (n int) {
		h.store(func(s *store.Store) {
			all, err := s.ListPeople()
			if err != nil || len(all) != 2 {
				t.Fatalf("%v %v", all, err)
			}
			for _, p := range all {
				n += len(p.Companies)
			}
		})
		return n
	}
	if n := companies(); n != 0 {
		t.Fatalf("%d companies came in unasked", n)
	}
	if err := os.Rename(f+".undo", f+".first"); err != nil {
		t.Fatal(err)
	}
	if out := h.run("2 known who get more", f, "--apply", "--companies"); strings.Contains(out, "left out") || companies() != 3 {
		t.Fatalf("%d companies\n%s", companies(), out)
	}
}

func TestAnUndoNeedsForceWhileNotesAreFiledByPerson(t *testing.T) {
	h := newImportHome(t)
	h.store(func(s *store.Store) {
		if _, err := s.ListPeople(); err != nil {
			t.Fatal(err)
		}
	})
	before, f := h.rows(), h.file(omarLine)
	h.run("1 new people", f, "--apply")
	once := h.rows()
	for health, want := range map[string]string{
		`{"memory_people_dirs":"on"}`: "is on in the running KARMAX",
		`{"loops":[]}`:                "did not say",
		"":                            "did not say",
	} {
		daemonSays(t, health)
		t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", "off") // what a shell has does not count
		if out, err := h.try("--undo", f+".undo", "--apply"); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "--force") {
			t.Fatalf("%q: %v\n%s", health, err, out)
		}
		if out := h.run("--apply --force", "--undo", f+".undo"); !strings.Contains(out, want) {
			t.Fatalf("%q: %s", health, out)
		}
		if h.rows() != once {
			t.Fatalf("%q: something was taken away", health)
		}
	}
	daemonSays(t, `{"memory_people_dirs":"on"}`)
	h.run("1 go", "--undo", f+".undo", "--apply", "--force")
	if h.rows() != before {
		t.Fatal("not where it began")
	}
	h.run("1 new people", h.file(ashaLine), "--apply") // the switch is no matter to an import
	if _, err := h.try(f, "--force"); err == nil {
		t.Fatal("--force without --undo was taken")
	}
	daemonSays(t, `{"memory_people_dirs":"shadow"}`)
	h.run("0 go, 0 stay, 1 are gone already", "--undo", f+".undo", "--apply")
}

func TestWhatCannotBeComparedIsSaid(t *testing.T) {
	h := newImportHome(t)
	if out := h.run("1 new people", h.file(omarLine)); strings.Contains(out, "Warning") {
		t.Fatal(out)
	}
	t.Setenv("KARMAX_GOOGLE_ACCOUNT", "work") // a label is no address
	h.run("no mail address (KARMAX_GOOGLE_ACCOUNT) of the operator", h.file(omarLine))
	t.Setenv("KARMAX_GITHUB_SCOPE", "*=acme/*")
	h.run("no mail address (KARMAX_GOOGLE_ACCOUNT) and no GitHub login (KARMAX_GITHUB_SCOPE) of the operator", h.file(omarLine))
	linkedAre(t, nil, []string{"the one KARMAX speaks through"})
	h.run("did not say which account it is linked to (the one KARMAX speaks through)", h.file(omarLine))
	if out := h.run("1 new people", h.file(line("Zoya Khan", ""))); strings.Contains(out, "bridge") {
		t.Fatalf("warned of a bridge no line has to do with\n%s", out)
	}
	h.store(func(s *store.Store) { // the directory may know them instead
		p, err := s.CreatePerson(store.Person{Name: "Ram Verma", Role: "operator"})
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range []store.PersonHandle{{Channel: "email", ID: "ram@example.com"}, {Channel: "github", ID: "ram-codes"}} {
			x.PersonID = p.ID
			if err := s.LinkHandle(x); err != nil {
				t.Fatal(err)
			}
		}
	})
	if out := h.run("1 new people", h.file(omarLine)); strings.Contains(out, "of the operator") {
		t.Fatal(out)
	}
}

func TestAnUndoFileOfAnImportThatNeverWasIsRecognised(t *testing.T) {
	h := newImportHome(t)
	f := h.file(omarLine)
	stopped := `{"id":"p-000000000000","new":true,"name":"Omar Haddad","role":"outsider","slug":"omar-haddad"}` + "\n"
	write := func(what string) {
		if err := os.WriteFile(f+".undo", []byte(what), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(want string) {
		t.Helper()
		if out, err := h.try(f, "--apply"); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%v\n%s\nwant %q", err, out, want)
		}
		h.run("--apply will refuse", f)
	}
	write(stopped)
	refused("nothing in it is in the directory")
	write(stopped[:40]) // stopped while writing it
	refused("no whole undo file")
	if err := os.Remove(f + ".undo"); err != nil {
		t.Fatal(err)
	}
	h.run("1 new people", f, "--apply")
	more := h.file(omarLine, ashaLine)
	raw, err := os.ReadFile(f + ".undo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(more+".undo", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.try(more, "--apply"); err == nil || !strings.Contains(err.Error(), "keep it under another name") {
		t.Fatalf("the undo of a real import: %v", err)
	}
	// One for somebody known, of which nothing came through.
	var id string
	h.store(func(s *store.Store) {
		p, _, err := s.PersonBySlug("omar-haddad")
		if err != nil {
			t.Fatal(err)
		}
		id = p.ID
	})
	if err := os.WriteFile(more+".undo", []byte(`{"id":"`+id+`","new":false,"name":"Omar Haddad","role":"outsider","aliases":["Haddu"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.try(more, "--apply"); err == nil || !strings.Contains(err.Error(), "nothing in it is in the directory") {
		t.Fatalf("%v", err)
	}
}

func TestTheDryRunSaysWhoOnlyANameFindsAndWhatNamesNowFind(t *testing.T) {
	h := newImportHome(t)
	h.store(func(s *store.Store) {
		if _, err := s.CreatePerson(store.Person{Name: "Priya Raman", Role: "outsider"}); err != nil {
			t.Fatal(err)
		}
		// Omar Haddad and Zoya do; "Priya Raman" did before, and two are called Omar.
		for _, n := range []string{"omar haddad", "Zoya", "Priya Raman", "Omar", "Quentin"} {
			if err := s.CountUnresolvedName(n, "facts/people/x.md", time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	})
	f := h.file(omarLine, line("Omar Siddiqui", ""), line("Zoya Khan", `"aliases":["Zoya"]`))
	for _, args := range [][]string{{f}, {f, "--apply"}} {
		out := h.run("2 of the new people come in without a handle", args...)
		if !strings.Contains(out, "2 of the 5 names nobody had") {
			t.Fatal(out)
		}
	}
}
