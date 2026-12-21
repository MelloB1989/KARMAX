package views

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// Limits on what a source may return.
const (
	MaxOutput = 4 << 20
	MaxRows   = 10000
	maxDepth  = 64
)

// Rows is what a source returns: items with their columns in first-seen
// order, and the raw text for the text, markdown and log layouts.
type Rows struct {
	Columns []string
	Items   []map[string]any
	Text    string
}

// ParseFormat reads a source's output in format.
func ParseFormat(format string, data []byte) (Rows, error) {
	if len(data) > MaxOutput {
		return Rows{}, fmt.Errorf("output is larger than %d MiB", MaxOutput>>20)
	}
	if !utf8.Valid(data) {
		data = bytes.ToValidUTF8(data, []byte("�"))
	}
	switch format {
	case "json":
		return parseJSON(data)
	case "jsonl":
		return parseJSONL(data)
	case "table":
		return parseTable(string(data)), nil
	case "text":
		return parseText(string(data)), nil
	case "markdown":
		return Rows{Text: string(data)}, nil
	}
	return Rows{}, fmt.Errorf("unknown format %q", format)
}

// rowsBuilder collects items and their columns in first-seen order.
type rowsBuilder struct {
	r    Rows
	seen map[string]bool
}

func (b *rowsBuilder) add(v any, keys []string) {
	if len(b.r.Items) >= MaxRows {
		return
	}
	m, ok := v.(map[string]any)
	if !ok {
		m, keys = map[string]any{"value": v}, []string{"value"}
	}
	if b.seen == nil {
		b.seen = map[string]bool{}
	}
	for _, k := range keys {
		if !b.seen[k] {
			b.seen[k] = true
			b.r.Columns = append(b.r.Columns, k)
		}
	}
	b.r.Items = append(b.r.Items, m)
}

func parseJSON(data []byte) (Rows, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var b rowsBuilder
	t, err := dec.Token()
	if err == io.EOF {
		return Rows{}, errors.New("no JSON in the output")
	}
	if err != nil {
		return Rows{}, jsonErr(err)
	}
	switch t {
	case json.Delim('['):
		if err := decodeItems(dec, &b); err != nil {
			return Rows{}, err
		}
	case json.Delim('{'):
		obj, keys := map[string]any{}, []string(nil)
		found := false
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return Rows{}, jsonErr(err)
			}
			k, _ := kt.(string)
			if k == "items" && !found {
				vt, err := dec.Token()
				if err != nil {
					return Rows{}, jsonErr(err)
				}
				if vt == json.Delim('[') {
					found = true
					if err := decodeItems(dec, &b); err != nil {
						return Rows{}, err
					}
					continue
				}
				v, _, err := decodeAfter(dec, vt, 1)
				if err != nil {
					return Rows{}, err
				}
				obj[k], keys = v, append(keys, k)
				continue
			}
			v, _, err := decodeValue(dec, 1)
			if err != nil {
				return Rows{}, err
			}
			if _, dup := obj[k]; !dup {
				keys = append(keys, k)
			}
			obj[k] = v
		}
		if _, err := dec.Token(); err != nil {
			return Rows{}, jsonErr(err)
		}
		if !found {
			b.add(obj, keys)
		}
	default:
		return Rows{}, errors.New("JSON output is neither a list nor an object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return Rows{}, errors.New("JSON output has more after its value")
	}
	return b.r, nil
}

// decodeItems reads an array's elements, after its [, and its ].
func decodeItems(dec *json.Decoder, b *rowsBuilder) error {
	for dec.More() {
		v, keys, err := decodeValue(dec, 1)
		if err != nil {
			return err
		}
		b.add(v, keys)
	}
	_, err := dec.Token()
	return jsonErr(err)
}

// decodeValue reads one value, and an object's keys in order.
func decodeValue(dec *json.Decoder, depth int) (any, []string, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, nil, jsonErr(err)
	}
	return decodeAfter(dec, t, depth)
}

func decodeAfter(dec *json.Decoder, t json.Token, depth int) (any, []string, error) {
	if depth > maxDepth {
		return nil, nil, fmt.Errorf("JSON is nested deeper than %d", maxDepth)
	}
	switch t {
	case json.Delim('['):
		out := []any{}
		for dec.More() {
			v, _, err := decodeValue(dec, depth+1)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, v)
		}
		_, err := dec.Token()
		return out, nil, jsonErr(err)
	case json.Delim('{'):
		out, keys := map[string]any{}, []string(nil)
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, nil, jsonErr(err)
			}
			k, _ := kt.(string)
			v, _, err := decodeValue(dec, depth+1)
			if err != nil {
				return nil, nil, err
			}
			if _, dup := out[k]; !dup {
				keys = append(keys, k)
			}
			out[k] = v
		}
		_, err := dec.Token()
		return out, keys, jsonErr(err)
	}
	if _, ok := t.(json.Delim); ok {
		return nil, nil, fmt.Errorf("bad JSON: unexpected %v", t)
	}
	return t, nil, nil
}

func jsonErr(err error) error {
	if err == nil {
		return nil
	}
	if err == io.EOF || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("bad JSON: it ends too soon")
	}
	return fmt.Errorf("bad JSON: %v", strings.TrimPrefix(err.Error(), "json: "))
}

func parseJSONL(data []byte) (Rows, error) {
	var b rowsBuilder
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(line))
		dec.UseNumber()
		v, keys, err := decodeValue(dec, 1)
		if err == nil {
			if _, e := dec.Token(); e != io.EOF {
				err = errors.New("bad JSON: more after the value")
			}
		}
		if err != nil {
			return Rows{}, fmt.Errorf("line %d: %v", i+1, err)
		}
		b.add(v, keys)
	}
	return b.r, nil
}

// parseTable reads a header row and rows, split on tabs when the header has
// one, else on spaces with the last column taking the rest of the line.
func parseTable(s string) Rows {
	var lines []string
	for l := range strings.SplitSeq(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return Rows{}
	}
	tabs := strings.Contains(lines[0], "\t")
	split := func(l string, n int) []string {
		if tabs {
			return strings.Split(l, "\t")
		}
		f := strings.Fields(l)
		if n > 0 && len(f) > n {
			// the last column keeps its spaces
			rest := l
			for _, x := range f[:n-1] {
				rest = strings.TrimLeft(rest, " \t")
				rest = rest[len(x):]
			}
			f = append(f[:n-1], strings.TrimSpace(rest))
		}
		return f
	}
	var cols []string
	seen := map[string]bool{}
	for i, h := range split(lines[0], 0) {
		h = strings.TrimSpace(h)
		if h == "" {
			h = fmt.Sprintf("col%d", i+1)
		}
		base := h
		for n := 2; seen[h]; n++ {
			h = fmt.Sprintf("%s_%d", base, n)
		}
		seen[h] = true
		cols = append(cols, h)
	}
	r := Rows{Columns: cols}
	for _, l := range lines[1:] {
		if len(r.Items) >= MaxRows {
			break
		}
		cells := split(l, len(cols))
		m := make(map[string]any, len(cols))
		for i, c := range cols {
			if i < len(cells) {
				m[c] = strings.TrimSpace(cells[i])
			} else {
				m[c] = ""
			}
		}
		r.Items = append(r.Items, m)
	}
	return r
}

func parseText(s string) Rows {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	r := Rows{Columns: []string{"line"}, Text: s}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > MaxRows {
		lines = lines[len(lines)-MaxRows:]
	}
	if s == "" {
		lines = nil
	}
	for _, l := range lines {
		r.Items = append(r.Items, map[string]any{"line": l})
	}
	return r
}
