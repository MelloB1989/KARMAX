package comms_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// A provider's send, as it appears in the source: a method that delivers to a
// person, or the API call or command line a path builds to do so.
var sendMethods = map[string]bool{
	"SendReplying": true, "PostMessage": true, "PostMessageContext": true, "SendMessage": true,
	"UpdateMessage": true, "UpdateMessageContext": true, "UploadFileV2": true, "UploadFileV2Context": true, "UploadFileContext": true,
	"runSend": true,
}

var sendCalls = []string{
	"chat.postMessage", "chat.update", "/messages/send", "chat messages create", "chat messages send",
	"gmail send", "calendar create", "events insert", "/comments", "/reviews", "/merge",
}

// unguardedSends are the sends allowed outside the guard, each with why. The
// key is package-relative file and enclosing function.
var unguardedSends = map[string]string{
	"comms/manager.go deliver":                       "Manager.send's provider call; send and sendOnce guard it",
	"comms/whatsapp/whatsapp.go sendChunks":          "the adapter's Send; reached only through Manager.send",
	"comms/whatsapp/whatsapp.go SendFile":            "the adapter's SendFile; reached only through Manager.SendFile",
	"comms/slack/slack.go Send":                      "the adapter's Send; reached only through Manager.send",
	"comms/slack/slack.go SendEmbed":                 "cards: no caller outside tests",
	"comms/slack/slack.go SendFile":                  "the adapter's SendFile; reached only through Manager.SendFile",
	"comms/webhookchat/webhookchat.go post":          "the adapter's provider call; reached only through Manager.send, SendFile and PostThreadID",
	"comms/webhookchat/webhookchat.go HandleInbound": "checks an inbound request is a POST; sends nothing",
	"comms/whatsapp/presence.go SetTyping":           "a typing indicator, not a message",
	"comms/slack/threads.go PostThread":              "the adapter's PostThread; reached only through Manager.PostThreadID",
	"comms/slack/approvals.go PostApproval":          "approval card with no caller",
	"comms/slack/approvals.go resolveApproval":       "edits KARMAX's own card in place after a button press: repeating it changes nothing",
	"sources/googleacct/chat.go gwsSend":             "the provider call of Send and SendDirect, which guard it",
	"sources/googleacct/calendar.go create":          "Create's provider call; Create guards it",
	"connectors/github/act.go merge":                 "a merge happens once at GitHub: a second one is refused there",
}

// Every send to a person outside the guard is listed above, with a reason:
// a new path that sends cannot slip in without going through comms.Guarded,
// Begin or the manager.
func TestEverySendGoesThroughTheGuard(t *testing.T) {
	root := filepath.Join("..")
	fset := token.NewFileSet()
	var found []string
	listed := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			guarded := false
			var sends []token.Pos
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
						if sel.Sel.Name == "Guarded" || sel.Sel.Name == "Begin" {
							guarded = true
						}
						if sendMethods[sel.Sel.Name] {
							sends = append(sends, x.Pos())
						}
					}
				case *ast.SelectorExpr:
					// smtp.SendMail, called or handed on as a value; and in a
					// chat adapter, any POST to its platform.
					id, ok := x.X.(*ast.Ident)
					if ok && (id.Name == "smtp" && x.Sel.Name == "SendMail" ||
						id.Name == "http" && x.Sel.Name == "MethodPost" && strings.HasPrefix(rel, "comms/")) {
						sends = append(sends, x.Pos())
					}
				case *ast.BasicLit:
					if x.Kind != token.STRING {
						return true
					}
					v, err := strconv.Unquote(x.Value)
					if err != nil {
						return true
					}
					for _, c := range sendCalls {
						if v == c || strings.HasSuffix(v, c) && strings.Contains(v, "%") {
							sends = append(sends, x.Pos())
						}
					}
				}
				return true
			})
			if len(sends) == 0 || guarded {
				continue
			}
			key := rel + " " + fn.Name.Name
			listed[key] = true
			if _, ok := unguardedSends[key]; !ok {
				found = append(found, key+" ("+fset.Position(sends[0]).String()+")")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key := range unguardedSends {
		if !listed[key] {
			found = append(found, key+": listed, but sends nothing unguarded any more; take it off the list")
		}
	}
	sort.Strings(found)
	if len(found) > 0 {
		t.Errorf("sends outside the guard (wrap them in comms.Guarded, or list them with a reason):\n%s",
			strings.Join(found, "\n"))
	}
}
