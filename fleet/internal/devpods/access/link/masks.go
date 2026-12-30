package link

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"sync"
)

// Masked stands where a value was.
const Masked = "[masked]"

const headLen = 8

// masks finds values in text without keeping them: of each value, and of each
// way to write it, it has the first 8 bytes, the length and a keyed sum.
type masks struct {
	mu    sync.RWMutex
	key   [32]byte
	first [256]bool
	heads map[[headLen]byte][]pattern
}

type pattern struct {
	n   int
	sum [32]byte
}

func newMasks() *masks {
	m := &masks{heads: map[[headLen]byte][]pattern{}}
	_, _ = rand.Read(m.key[:]) // never fails
	return m
}

// sum is the keyed sum of b. sha256 copies a last block that is not full into
// memory of its own, which nobody can clear: so the block is filled here, with
// zeros. A pattern has the length beside the sum, so two values stay apart.
func (m *masks) sum(b []byte) [32]byte {
	in := make([]byte, (len(m.key)+len(b)+sha256.BlockSize-1)/sha256.BlockSize*sha256.BlockSize)
	copy(in[copy(in, m.key[:]):], b)
	defer clear(in)
	return sha256.Sum256(in)
}

// least is the shortest value that can be masked: a shorter one would hide
// ordinary words too. access.Broker takes none from the person either.
const least = 16

// add makes a value known: as it is, URL-encoded, in hex, and in base64, there
// also as a part of something longer, as in the header of basic authentication.
// It is false for a value that is too short.
func (m *masks) add(v []byte) bool {
	if len(v) < least {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.addOne(v)
	m.addEscaped(v)
	for _, digits := range []string{"0123456789abcdef", "0123456789ABCDEF"} {
		out := make([]byte, 0, 2*len(v))
		for _, c := range v {
			out = append(out, digits[c>>4], digits[c&15])
		}
		m.addOne(out)
		clear(out)
	}
	for before := range 3 {
		// The characters that depend on v alone, whatever stands around it.
		in := make([]byte, before+len(v))
		copy(in[before:], v)
		from, to := (before*8+5)/6, len(in)*8/6
		for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
			out := make([]byte, enc.EncodedLen(len(in)))
			enc.Encode(out, in)
			m.addOne(out[from:to])
			m.addEscaped(out[from:to])
			clear(out)
		}
		clear(in)
	}
	return true
}

func (m *masks) addEscaped(v []byte) {
	for _, keep := range []string{"-_.~", "-_.~$&+=:@"} {
		for _, hex := range []string{"0123456789ABCDEF", "0123456789abcdef"} {
			out := make([]byte, 0, 3*len(v))
			for _, c := range v {
				if c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || strings.IndexByte(keep, c) >= 0 {
					out = append(out, c)
				} else {
					out = append(out, '%', hex[c>>4], hex[c&15])
				}
			}
			m.addOne(out)
			clear(out)
		}
	}
}

func (m *masks) addOne(v []byte) {
	head, p := [headLen]byte(v), pattern{len(v), m.sum(v)}
	for _, have := range m.heads[head] {
		if have == p {
			return
		}
	}
	m.first[v[0]] = true
	m.heads[head] = append(m.heads[head], p)
}

// apply masks text and says how often. A value may be broken over lines, have
// JSON's escapes in it, or be cut off after its first 8 bytes. Unless this is
// the end, a last part that may be the start of a value is held back as rest.
func (m *masks) apply(text string, end bool) (out, rest string, found int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.heads) == 0 {
		return text, "", 0
	}
	var b strings.Builder
	from := 0
	for i := 0; i < len(text); i++ {
		if !m.first[text[i]] {
			continue
		}
		to, more := m.match(text, i)
		if more && !end {
			b.WriteString(text[from:i])
			return b.String(), text[i:], found
		}
		if to > i {
			b.WriteString(text[from:i])
			b.WriteString(Masked)
			from, i = to, to-1
			found++
		}
	}
	b.WriteString(text[from:])
	return b.String(), "", found
}

// match looks for a value at text[i:]: it ends at to, 0 for none. more says that
// the text ends before it can be told; to is then what it would be at the end.
func (m *masks) match(text string, i int) (to int, more bool) {
	head, end, short := gather(nil, text, i, headLen)
	if len(head) < headLen {
		if short {
			for h := range m.heads {
				if string(h[:len(head)]) == string(head) {
					return 0, true
				}
			}
		}
		return 0, false
	}
	longest, cut := 0, 0
	for _, p := range m.heads[[headLen]byte(head)] {
		got, stop, short := gather(head, text, end, p.n)
		more = more || short
		if len(got) < p.n {
			cut = max(cut, stop)
		} else if p.n > longest && m.sum(got) == p.sum {
			longest, to = p.n, stop
		}
	}
	if longest == 0 {
		to = cut // a value that was cut off: what there is of it goes
	}
	return to, more
}

// gather adds to have the characters of text from i on until there are n,
// without line ends and backslashes. It stops at a character that no value has;
// more says that it was the text that ended.
func gather(have []byte, text string, i, n int) (out []byte, stop int, more bool) {
	out = append(make([]byte, 0, n), have...)
	for skipped := 0; len(out) < n; i++ {
		if i >= len(text) {
			return out, i, true
		}
		switch c := text[i]; {
		case c == '\n' || c == '\r' || c == '\\':
			if c == '\\' && i+1 < len(text) && (text[i+1] == 'n' || text[i+1] == 'r') {
				i++
			}
			if skipped++; skipped > n+headLen {
				return out, i, false
			}
		case c <= ' ' || c >= 0x7f || c == '"':
			return out, i, false
		default:
			out = append(out, c)
		}
	}
	return out, i, false
}

// stream is the masking of one text that comes in pieces.
type stream struct {
	m     *masks
	rest  string
	found int
}

func (s *stream) next(piece string, end bool) string {
	out, rest, found := s.m.apply(s.rest+piece, end)
	s.rest, s.found = rest, s.found+found
	return out
}
