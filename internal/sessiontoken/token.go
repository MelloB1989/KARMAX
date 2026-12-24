// Package sessiontoken lets one API token, which many of KARMAX's sessions
// share, say which session shows it. A session is given the shared token with a
// signed name behind it; the token alone still opens the same routes, and the
// name only says who asks.
//
// The names are signed with a key this process makes for itself, so a session
// can neither give itself another's name nor keep one over a restart.
package sessiontoken

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
)

// Bearer is whom a token was given to: one run of a session of the
// supervisor's, which works for whoever its running turn answers, or a process started
// for one piece of work, by the source of that work.
type Bearer struct {
	Session string         `json:"s,omitempty"`
	Source  *memory.Source `json:"f,omitempty"`
	// Confined is the key of the session of another circle that has it, whose
	// turns its calls belong to. It gives no rights: those are Source's.
	Confined string `json:"c,omitempty"`
}

var key = func() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails: the program ends instead
	return b
}()

var enc = base64.RawURLEncoding

func sign(signed string) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(signed))
	return enc.EncodeToString(h.Sum(nil))
}

func with(token string, b Bearer) string {
	raw, err := json.Marshal(b)
	if token == "" || err != nil {
		return token
	}
	signed := token + "." + enc.EncodeToString(raw)
	return signed + "." + sign(signed)
}

// ForSession is token for this run of a session of the supervisor's.
func ForSession(token, run string) string { return with(token, Bearer{Session: run}) }

// ForSource is token for a process that works on something from this source. A
// source that says nothing adds nothing: whoever shows that is nobody known.
func ForSource(token string, s memory.Source) string { return ForConfined(token, s, "") }

// ForConfined is ForSource for the confined session key.
func ForConfined(token string, s memory.Source, key string) string {
	if !s.Operator && !s.Known() {
		return token
	}
	// Only what decides who is asking; the rest is nobody's business.
	return with(token, Bearer{Confined: key, Source: &memory.Source{Channel: s.Channel, Account: s.Account, Chat: s.Chat,
		Conversation: s.Conversation, Boundary: s.Boundary, Operator: s.Operator}})
}

// Read takes the shared token and the name apart. A name that is not signed
// leaves the token whole, and so one that nobody knows.
func Read(shown string) (token string, b Bearer) {
	i := strings.LastIndexByte(shown, '.')
	if i < 0 || !hmac.Equal([]byte(sign(shown[:i])), []byte(shown[i+1:])) {
		return shown, Bearer{}
	}
	token, name, _ := strings.Cut(shown[:i], ".")
	raw, err := enc.DecodeString(name)
	if err != nil || json.Unmarshal(raw, &b) != nil {
		return shown, Bearer{}
	}
	return token, b
}
