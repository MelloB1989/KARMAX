package link

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const mostJSONLine = 64 << 20

// filter copies r to w with the values masked, and says how many there were.
func (m *masks) filter(w io.Writer, r io.Reader) (int, error) {
	s := &stream{m: m}
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if err != nil && err != io.EOF {
			return s.found, err
		}
		if out := s.next(string(buf[:n]), err == io.EOF); out != "" {
			if _, err := io.WriteString(w, out); err != nil {
				return s.found, err
			}
		}
		if err == io.EOF {
			return s.found, nil
		}
	}
}

// block is one text of Claude's stream that comes in deltas.
type block struct {
	stream
	last  map[string]any // its last line, to say the rest with
	field string
}

// deltas are the kinds of delta with text in them, and the field that has it.
var deltas = map[string]string{"text_delta": "text", "thinking_delta": "thinking", "input_json_delta": "partial_json"}

// filterJSON is filter for Claude's stream-json. A value that is cut over
// several deltas is found too: the end of a delta that may be the start of a
// value is said with the next one of its block, or on its own before the block ends.
func (m *masks) filterJSON(w io.Writer, r io.Reader) (int, error) {
	found, open := 0, map[string]*block{}
	write := func(line []byte) error {
		out, _, n := m.apply(string(line), true)
		found += n
		_, err := io.WriteString(w, out+"\n")
		return err
	}
	flush := func(key string) error {
		b := open[key]
		if b == nil {
			return nil
		}
		delete(open, key)
		text := b.next("", true)
		found += b.found
		if text == "" {
			return nil
		}
		line, err := withText(b.last, b.field, text)
		if err != nil {
			return err
		}
		return write(line)
	}
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 64<<10), mostJSONLine)
	for lines.Scan() {
		line := lines.Bytes()
		key, field, text, msg := delta(line)
		if msg == nil {
			// Another line about a block ends its text, and the turn's result ends
			// all. Lines about other things may come between two deltas.
			for k := range open {
				if k == key || bytes.Contains(line, []byte(`"type":"result"`)) {
					if err := flush(k); err != nil {
						return found, err
					}
				}
			}
			if err := write(line); err != nil {
				return found, err
			}
			continue
		}
		b := open[key]
		if b != nil && b.field != field {
			if err := flush(key); err != nil {
				return found, err
			}
			b = nil
		}
		if b == nil {
			b = &block{stream: stream{m: m}, field: field}
			open[key] = b
		}
		b.last = msg
		out := b.next(text, false)
		if out == "" && text != "" {
			continue
		}
		line, err := withText(msg, field, out)
		if err != nil {
			return found, err
		}
		if err := write(line); err != nil {
			return found, err
		}
	}
	if err := lines.Err(); err != nil {
		return found, fmt.Errorf("a line of the stream: %w", err)
	}
	for k := range open {
		if err := flush(k); err != nil {
			return found, err
		}
	}
	return found, nil
}

// delta takes a line apart. msg is nil for one without a piece of text; key is
// then the block that it is about, "" for none in particular.
func delta(line []byte) (key, field, text string, msg map[string]any) {
	if !bytes.Contains(line, []byte(`"stream_event"`)) {
		return "", "", "", nil
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	if d.Decode(&msg) != nil || msg["type"] != "stream_event" {
		return "", "", "", nil
	}
	event, _ := msg["event"].(map[string]any)
	if event["index"] == nil {
		return "", "", "", nil
	}
	key = fmt.Sprint(msg["session_id"], " ", msg["parent_tool_use_id"], " ", event["index"])
	if event["type"] != "content_block_delta" {
		return key, "", "", nil
	}
	part, _ := event["delta"].(map[string]any)
	kind, _ := part["type"].(string)
	field = deltas[kind]
	text, ok := part[field].(string)
	if field == "" || !ok {
		return key, "", "", nil
	}
	return key, field, text, msg
}

func withText(msg map[string]any, field, text string) ([]byte, error) {
	event, _ := msg["event"].(map[string]any)
	part, ok := event["delta"].(map[string]any)
	if !ok {
		return nil, errors.New("a delta without its text")
	}
	part[field] = text
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	if err := e.Encode(msg); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}
