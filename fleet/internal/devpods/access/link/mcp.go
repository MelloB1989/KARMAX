package link

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// The tool with which the model asks the person a question. A devpod has no way
// to fleetd, so this server only says whether the question can be asked; fleetd
// reads the call itself from the turn's stream. In /opt/devpod/mcp.json the
// server's name is "fleet", so the tool is mcp__fleet__ask, as in every chat.
const askTool = `{"name":"ask","description":"Ask the person one question with 2 to 6 choices. It returns at once with \"asked\": then end your turn. The answer is their next message: the labels they chose, or words of their own, so give no choice \"Other\". Ask one question in a turn.",
"inputSchema":{"type":"object","required":["question","choices"],"additionalProperties":false,"properties":{
"question":{"type":"string","maxLength":1000},
"header":{"type":"string","maxLength":30,"description":"one or two words over the question"},
"multi":{"type":"boolean","description":"several choices may be taken"},
"choices":{"type":"array","minItems":2,"maxItems":6,"items":{"type":"object","required":["label"],"additionalProperties":false,"properties":{
"label":{"type":"string","maxLength":80},
"about":{"type":"string","maxLength":200,"description":"what it means"},
"suggested":{"type":"boolean","description":"the one that you would take; at most one"},
"why":{"type":"string","maxLength":160,"description":"one line, beside suggested"}}}}}}}`

type question struct {
	Question string `json:"question"`
	Header   string `json:"header"`
	Multi    bool   `json:"multi"`
	Choices  []struct {
		Label     string `json:"label"`
		About     string `json:"about"`
		Suggested bool   `json:"suggested"`
		Why       string `json:"why"`
	} `json:"choices"`
}

// check says what is wrong, for the model to ask again.
func (q question) check() error {
	long := func(what, s string, most int) error {
		if n := utf8.RuneCountInString(s); n > most {
			return fmt.Errorf("%s has %d characters, at most %d are possible", what, n, most)
		}
		return nil
	}
	if strings.TrimSpace(q.Question) == "" {
		return errors.New("question is missing")
	}
	if n := len(q.Choices); n < 2 || n > 6 {
		return fmt.Errorf("there are %d choices, it must be 2 to 6", n)
	}
	errs := []error{long("question", q.Question, 1000), long("header", q.Header, 30)}
	var labels []string
	suggested := 0
	for i, c := range q.Choices {
		at := fmt.Sprintf("choice %d: ", i+1)
		label := strings.TrimSpace(c.Label)
		if label == "" {
			errs = append(errs, errors.New(at+"label is missing"))
		} else if slices.ContainsFunc(labels, func(l string) bool { return strings.EqualFold(l, label) }) {
			errs = append(errs, errors.New(at+"its label is there twice"))
		}
		labels = append(labels, label)
		if c.Suggested {
			suggested++
		} else if c.Why != "" {
			errs = append(errs, errors.New(at+"why is for the suggested choice alone"))
		}
		if strings.ContainsAny(c.Why, "\r\n") {
			errs = append(errs, errors.New(at+"why must be one line"))
		}
		errs = append(errs, long(at+"label", c.Label, 80), long(at+"about", c.About, 200), long(at+"why", c.Why, 160))
	}
	if suggested > 1 {
		errs = append(errs, errors.New("more than one choice is suggested"))
	}
	return errors.Join(errs...)
}

// mcp is a Model Context Protocol server on stdin and stdout. Claude Code starts
// one for each turn, so one question for each server is one for each turn.
func (c command) mcp() error {
	asked := false
	lines := bufio.NewScanner(c.in)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ProtocolVersion string          `json:"protocolVersion"`
				Name            string          `json:"name"`
				Arguments       json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		bad := json.Unmarshal(lines.Bytes(), &m)
		if bad == nil && len(m.ID) == 0 {
			continue // a notification
		}
		answer := map[string]any{"jsonrpc": "2.0", "id": m.ID}
		fail := func(code int, text string) { answer["error"] = map[string]any{"code": code, "message": text} }
		switch {
		case bad != nil:
			answer["id"] = nil
			fail(-32700, "not a message of JSON-RPC")
		case m.Method == "initialize":
			version := m.Params.ProtocolVersion
			if version == "" {
				version = "2025-06-18"
			}
			answer["result"] = map[string]any{
				"protocolVersion": version, "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{"name": "fleet", "version": "1"},
			}
		case m.Method == "ping":
			answer["result"] = map[string]any{}
		case m.Method == "tools/list":
			answer["result"] = map[string]any{"tools": []json.RawMessage{json.RawMessage(askTool)}}
		case m.Method == "tools/call" && m.Params.Name == "ask":
			said, wrong := "asked", ask(m.Params.Arguments)
			if wrong == nil && asked {
				wrong = errors.New("one question is asked already in this turn: end your turn")
			}
			if wrong != nil {
				said = "not asked: " + wrong.Error()
			} else {
				asked = true
			}
			answer["result"] = map[string]any{"content": []any{map[string]any{"type": "text", "text": said}}, "isError": wrong != nil}
		default:
			fail(-32601, "there is no such method or tool")
		}
		line, err := json.Marshal(answer)
		if err != nil {
			return err
		}
		if _, err := c.out.Write(append(line, '\n')); err != nil {
			return err
		}
	}
	if err := lines.Err(); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func ask(arguments json.RawMessage) error {
	var q question
	d := json.NewDecoder(strings.NewReader(string(arguments)))
	d.DisallowUnknownFields()
	if err := d.Decode(&q); err != nil {
		return err
	}
	return q.check()
}
