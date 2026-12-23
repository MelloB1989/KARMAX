package workclaim

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

const resultMax = 4000 // bytes of a late result the present owner is given

// Result is asked before what a session made is sent or acted on. False means
// that the item has another owner now: it is not to be sent, and that owner has
// it. id names the result, so that the same one is not given twice; text must
// be free of secrets.
func (d *Desk) Result(ctx context.Context, s Stamp, id, what, text string) (send bool) {
	err := d.Fresh(ctx, s)
	if !errors.Is(err, work.ErrStale) {
		return true
	}
	it, err := d.item(ctx, s.Item)
	if err == nil && it.Status.Live() {
		err = d.send(ctx, Message{ID: deliveryID("stale", s.Item, id), Kind: Stale, Item: it.ID, About: what, Text: clip(text, resultMax),
			Say: "Whoever had this work before you, " + named(work.Owner{Kind: s.By.Kind, Sessions: []string{s.By.Session}}) +
				", finished something after it became yours. It was not sent to anybody. Use what is right in it."})
	}
	if err != nil {
		d.log.Error("work: a late result was held back and could not be given to the owner", zap.String("item", s.Item), zap.String("result", id), zap.Error(err))
	}
	return false
}

func clip(s string, most int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= most {
		return s
	}
	for most > 0 && !utf8.RuneStart(s[most]) {
		most--
	}
	return s[:most] + " […]"
}
