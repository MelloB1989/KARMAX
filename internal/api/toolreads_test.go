package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/tools"
)

// readsNeither is every tool of a working session that shows nothing of
// memory or of a chat's words. Mail, the calendar, tasks, approvals and the
// operator's place are shown to every working session, as before.
var readsNeither = canonical(`
	activity.recent app.push aws.read browser calendar.add call.start comms.escalate comms.send contact.add contact.update cost.report
	email.send file.list file.read file.write gcal.create gcal.read gcal.reschedule gcal.respond gchat.send
	github.accounts github.comment github.issue github.issues github.merge github.read github.reply github.review gmail.label gmail.read gmail.reply gmail.send
	google google.accounts google.calendar.create google.calendar.list google.chat.post google.drive.read
	google.drive.search google.mail.read google.mail.search google.mail.send google.schema
	harness.close harness.list harness.model harness.prune harness.send harness.show harness.stop
	http.request karmax.capabilities lyzn.status lyzn.work.claim lyzn.work.list lyzn.work.report memory.correct notify.push notify.send
	operator.whereabouts proposal.list propose recipe.write reminder.add resources.status review.resolve
	scheduler.add self.remind shell.exec slack.post slack.user task.create task.list task.progress task.start task.status task.update tools.load tools.search
	whatsapp.monitored whatsapp_monitor whatsapp.send_media whatsapp_answer_call whatsapp_bulk_send whatsapp_call_status whatsapp_check_numbers whatsapp_create_group
	whatsapp_delete_message whatsapp_edit_message whatsapp_end_call whatsapp_get_contact whatsapp_group_invite_link whatsapp_join_group
	whatsapp_leave_group whatsapp_list_contacts whatsapp_list_triggers whatsapp_place_call whatsapp_reject_call
	whatsapp_rename_group whatsapp_resolve whatsapp_send_message whatsapp_send_story whatsapp_set_presence whatsapp_set_typing whatsapp_status whatsapp_sync`)

// readCalls are the calls that read memory, the summaries of chats or a
// session's words.
var readCalls = map[string]bool{"As": true, "Recall": true, "SearchSemantic": true, "SearchSemanticWith": true, "SearchWith": true, "Answer": true,
	"HowtoNote": true, "ReadProfile": true, "ProfileSections": true, "ProfileSectionNamed": true, "SearchChatSummaries": true, "Consult": true, "readTranscript": true}

// askedElsewhere are tools that are handed readers which know the asker; that
// they hold to it is TestTheMemoryToolsAnswerTheirAsker (internal/agent).
var askedElsewhere = canonical(`memory.retrieve`)

// A new tool has to say here what it reads, and one that reads memory without
// asking for whom fails.
func TestEveryToolSaysWhatItReads(t *testing.T) {
	for name := range workerTools {
		n := 0
		for _, in := range []map[string]bool{askerTools, operatorReads, readsNeither} {
			if in[name] {
				n++
			}
		}
		if _, ok := chatReads[name]; ok {
			n++
		}
		if n != 1 {
			t.Errorf("%s is in %d of askerTools, operatorReads, chatReads and readsNeither: say what it reads, in one", name, n)
		}
	}
	for _, in := range []map[string]bool{askerTools, operatorReads, readsNeither} {
		for name := range in {
			if _, ok := workerTools[name]; !ok {
				t.Errorf("%s is no tool of a working session", name)
			}
		}
	}

	readers := 0
	for typ, tool := range toolTypes(t) {
		_, given := workerTools[tool.name]
		if !given || !tool.reads {
			continue
		}
		readers++
		switch {
		case readsNeither[tool.name]:
			t.Errorf("%s (%s) reads memory or chats, and readsNeither says it does not", tool.name, typ)
		case askerTools[tool.name] && !tool.asks && !askedElsewhere[tool.name]:
			t.Errorf("%s (%s) reads memory without memory.AskerFrom", tool.name, typ)
		}
	}
	if readers < 10 {
		t.Fatalf("only %d tools were seen to read; the scan no longer finds them", readers)
	}
}

type toolType struct {
	name        string
	reads, asks bool
}

// toolTypes is every tool type written in KARMAX, by package directory and name,
// with what its methods call.
func toolTypes(t *testing.T) map[string]*toolType {
	t.Helper()
	out := map[string]*toolType{}
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil {
				continue
			}
			recv := fn.Recv.List[0].Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			id, ok := recv.(*ast.Ident)
			if !ok {
				continue
			}
			key := filepath.ToSlash(filepath.Dir(p)) + "." + id.Name
			if out[key] == nil {
				out[key] = &toolType{}
			}
			tool := out[key]
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					called := ""
					switch f := n.Fun.(type) {
					case *ast.SelectorExpr:
						if pkg, ok := f.X.(*ast.Ident); !ok || pkg.Name != "errors" {
							called = f.Sel.Name
						}
					case *ast.Ident:
						called = f.Name
					}
					tool.reads = tool.reads || readCalls[called]
					tool.asks = tool.asks || called == "AskerFrom"
				case *ast.KeyValueExpr:
					k, _ := n.Key.(*ast.Ident)
					v, _ := n.Value.(*ast.BasicLit)
					if fn.Name.Name == "Manifest" && k != nil && k.Name == "Name" && v != nil && tool.name == "" {
						s, _ := strconv.Unquote(v.Value)
						tool.name = tools.CanonicalName(s)
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
