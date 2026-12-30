package link

import (
	"encoding/json"
	"strings"
	"testing"
)

const blue = `{"question":"Which blue?","header":"Colour","multi":false,"choices":[{"label":"Navy","about":"as the logo","suggested":true,"why":"it is used already"},{"label":"Sky"}]}`

// call asks in one turn, for each of the arguments, and gives what was said.
func call(t *testing.T, arguments ...string) (said []string) {
	t.Helper()
	in := `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n" + `{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"
	for _, a := range arguments {
		in += `{"jsonrpc":"2.0","id":"x","method":"tools/call","params":{"name":"ask","arguments":` + a + "}}\n"
	}
	code, out, errs := run(in, "devpod-link", "mcp")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 1+len(arguments) {
		t.Fatal(code, out, errs)
	}
	for _, l := range lines[1:] {
		var m struct {
			ID     string
			Result struct {
				IsError bool
				Content []struct{ Text string }
			}
		}
		if err := json.Unmarshal([]byte(l), &m); err != nil || m.ID != "x" || len(m.Result.Content) != 1 {
			t.Fatal(l, err)
		}
		text := m.Result.Content[0].Text
		if m.Result.IsError == (text == "asked") {
			t.Fatal(l)
		}
		said = append(said, text)
	}
	return said
}

func TestAsk(t *testing.T) {
	if said := call(t, blue, blue); said[0] != "asked" || !strings.Contains(said[1], "end your turn") {
		t.Fatal(said)
	}
	if said := call(t, `{"question":""}`, blue); said[0] == "asked" || said[1] != "asked" {
		t.Fatal("after a mistake it cannot ask again:", said)
	}
	choices := func(c string) string { return `{"question":"q","choices":[` + c + `]}` }
	for arguments, part := range map[string]string{
		`{"question":" ","choices":[{"label":"a"},{"label":"b"}]}`:                                 "question is missing",
		`{"question":"` + strings.Repeat("é", 1001) + `","choices":[{"label":"a"},{"label":"b"}]}`: "1001 characters",
		choices(`{"label":"a"}`): "2 to 6",
		choices(strings.Repeat(`{"label":"a"},`, 6) + `{"label":"b"}`):           "2 to 6",
		choices(`{"label":"a"},{"label":"a "}`):                                  "twice",
		choices(`{"label":"a"},{}`):                                              "choice 2: label is missing",
		choices(`{"label":"a","suggested":true},{"label":"b","suggested":true}`): "more than one",
		choices(`{"label":"a","why":"because"},{"label":"b"}`):                   "suggested choice alone",
		choices(`{"label":"a","suggested":true,"why":"1\n2"},{"label":"b"}`):     "one line",
		choices(`{"label":"a","other":1},{"label":"b"}`):                         "unknown field",
		choices(`{"label":"` + strings.Repeat("x", 81) + `"},{"label":"b"}`):     "81 characters",
	} {
		if said := call(t, arguments)[0]; !strings.Contains(said, part) {
			t.Errorf("%.80s: %s", arguments, said)
		}
	}
	if !json.Valid([]byte(askTool)) {
		t.Fatal("the tool's description is no JSON")
	}
	if _, out, _ := run(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\nnonsense\n"+`{"jsonrpc":"2.0","id":2,"method":"else"}`+"\n", "devpod-link", "mcp"); !strings.Contains(out, `"name":"ask"`) || !strings.Contains(out, "-32700") || !strings.Contains(out, "-32601") {
		t.Fatal(out)
	}
}
