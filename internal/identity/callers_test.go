package identity

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// chatChecks are the names that answer "is this the operator's chat?", which
// says nothing of who wrote. Only the functions below may use them; "is this
// the operator?" is FromOperator, which reads the sender from the event.
var chatChecks = map[string]bool{
	"IsOperatorChat": true, "InOperatorChat": true, "isOperatorChat": true,
	"operatorChats": true, "OperatorChats": true, "sender_is_operator": true,
	"sender_role": true, "RoleOf": true, "WHATSAPP_OPERATOR_CHATS": true,
}

var chatChecksAllowed = map[string]string{
	"internal/bus/cause.go reserved":                               "takes the field out of what others post",
	"internal/runtime/peoplepreview.go previewOperatorChats":       "the configured chats, to print what would change",
	"internal/runtime/memoryhost.go jobs":                          "the configured accounts, as names of the operator in a fact",
	"internal/runtime/peopleimport.go OperatorsOwn":                "the configured accounts, which an import of people refuses to give anybody",
	"internal/agent/people.go SetOperatorChats":                    "sets them",
	"internal/agent/people.go AddOperatorChats":                    "sets them",
	"internal/agent/people.go IsOperatorChat":                      "where a message went, not who wrote one",
	"internal/agent/people.go InOperatorChat":                      "the chat's answer, for FromOperator",
	"cmd/karmax/call_cmd.go resolveCallTarget":                     "whom a call goes to",
	"internal/comms/manager.go alertTargetFor":                     "where an alert goes",
	"internal/comms/manager.go sendAlert":                          "where an alert goes",
	"internal/comms/manager.go publishInbound":                     "passes on what the channel says of the sender",
	"internal/comms/whatsapp/whatsapp.go metadata":                 "what the channel says of the sender",
	"internal/contextbench/surface_agent.go Build":                 "a made-up message",
	"internal/runtime/wasmhost.go OperatorChats":                   "the configured chats",
	"internal/tools/builtin/whatsapp_integration.go Execute":       "which chats are watched",
	"internal/tools/builtin/whatsapp_integration.go OperatorChats": "the configured chats",
	"internal/wasmloop/host.go Kit":                                "the configured chats",
	"internal/wasmloop/host.go dispatch":                           "the configured chats",
	"pkg/loopwasm/kit.go OperatorChats":                            "the configured chats",
	"internal/agent/agent.go Agent":                                "the configured chats",
	"internal/runtime/identityhost.go learnedAliases":              "lists what was learned beside what is configured",
	"internal/agent/identity.go senderLine":                        "tells the model what the channel says of the sender; empty for an unverified one",
	"internal/comms/whatsapp/whatsapp.go speakerOf":                "asks about the sender's account",
	"internal/runtime/suggesthost.go persons":                      "asks who the members of a chat are, by their accounts",
	"internal/identity/identity.go RoleOf":                         "asks about an account, not a chat",
	"internal/identity/whatsapp.go NoteWhatsApp":                   "leaves out KARMAX's own account",
	"internal/identity/identity.go IsOperator":                     "asks about an account, not a chat",
	"internal/identity/identity.go NameOf":                         "how somebody is named",
	"internal/identity/identity.go Attribute":                      "how somebody is named",
	"internal/identity/identity.go Describe":                       "how somebody is named",
	"internal/runtime/identityhost.go speakerLabeller":             "labels old messages for reading",
	"internal/agent/agent.go memorySource":                         "who reads the answer, together with FromOperator",
	"internal/runtime/loopask.go inOperatorsOwnChat":               "who reads the answer; callers ask triggerFromOperator too",
	"internal/agent/people.go FromOperator":                        "hands the chat's answer to identity.FromOperator",
	"internal/agent/lanekey.go isOperatorMessage":                  "where the operator wrote, together with FromOperator",
	"internal/agent/lanekey.go partyOf":                            "keeps each sender there apart; gives nobody rights",
	"internal/runtime/howtohost.go goesToOperator":                 "where a result goes",
	"internal/runtime/workhost.go approvalGap":                     "whether the configured chats name an account of the operator's",
	"internal/workroute/facts.go fromChat":                         "what the channel says of the sender; keeps their direct chat to the operator, gives nobody rights",
	"internal/runtime/packhost.go taskAsker":                       "who reads the answer, together with FromOperator",
	"internal/agent/lanedid.go withSent":                           "where a message went",
	"internal/agent/policy.go reportable":                          "where a message went",
	"internal/agent/turnfailed.go tellOperatorTurnFailed":          "where the notice goes, after FromOperator",
	"internal/comms/envelope.go envelopePayload":                   "takes an unverified sender's role away",
	"internal/comms/manager.go Manager":                            "the configured chats",
	"internal/comms/manager.go NewManager":                         "makes the map",
	"internal/comms/manager.go SetOperatorChats":                   "sets them",
	"internal/comms/commstest/suite.go checkTokens":                "a test: the claim must be refused",
	"internal/comms/manager.go isOperatorTarget":                   "where a message goes",
	"internal/runtime/loopask.go triggerFromOperator":              "hands the chat's answer to identity.FromOperator",
	"internal/runtime/reflexhost.go sentToOperator":                "where a message went",
	"internal/runtime/identityhost.go newIdentity":                 "the configured accounts",
	"internal/runtime/peoplehost.go operatorChatOf":                "where a message goes",
	"internal/runtime/voicehost.go operatorDM":                     "where a message goes",
	"internal/runtime/runtime.go KarmaxRuntime":                    "the configured chats",
	"internal/runtime/runtime.go New":                              "reads the configuration",
	"internal/runtime/runtime.go setAlertChats":                    "where an alert goes",
	"internal/opsask/reply.go fromOperator":                        "an ask's own senders and direct chats, never an unverified one",
	"internal/comms/whatsapp/whatsapp.go shouldPace":               "where a message goes",
	"internal/comms/whatsapp/whatsapp.go isOperatorChat":           "where a message goes",
}

// TestNobodyDecidesTheOperatorByChatAlone fails when code outside the list
// asks about the chat. A new caller wants FromOperator.
func TestNobodyDecidesTheOperatorByChatAlone(t *testing.T) {
	const root = "../.."
	seen := map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (!strings.HasPrefix(rel, "cmd") && !strings.HasPrefix(rel, "internal") && !strings.HasPrefix(rel, "pkg") || d.Name() == "testdata" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			ast.Inspect(decl, func(n ast.Node) bool {
				var name string
				switch n := n.(type) {
				case *ast.Ident:
					name = n.Name
				case *ast.BasicLit:
					if n.Kind == token.STRING {
						name, _ = strconv.Unquote(n.Value)
					}
				}
				if chatChecks[name] {
					key := rel + " " + declName(decl)
					seen[key] = true
					if chatChecksAllowed[key] == "" {
						t.Errorf("%s: %s uses %s, which goes by the chat: use FromOperator, or say in chatChecksAllowed why not",
							fset.Position(n.Pos()), declName(decl), name)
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
	for key := range chatChecksAllowed {
		if !seen[key] {
			t.Errorf("chatChecksAllowed lists %q, which no longer asks: remove it", key)
		}
	}
}

func declName(d ast.Decl) string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		return d.Name.Name
	case *ast.GenDecl:
		if len(d.Specs) > 0 {
			switch s := d.Specs[0].(type) {
			case *ast.TypeSpec:
				return s.Name.Name
			case *ast.ValueSpec:
				return s.Names[0].Name
			}
		}
	}
	return "?"
}
