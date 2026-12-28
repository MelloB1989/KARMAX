package desk

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// What the queue does with a message that stands in the box: Typed says that it stands, and Say is to press Enter only.
// A person at the terminal presses it in between: Say must not paste the text a second time.
func TestReviewSayAfterEnterAtTheTerminal(t *testing.T) {
	t.Parallel()
	d, keys, screen := BoxDesk(t)
	ctx, text := context.Background(), "deploy it now"
	eventually(t, "an empty box", func() bool { why, err := d.Taking(ctx, "lead-shop"); return err == nil && why == "" })
	keys("-l", text)
	if _, err := d.tmux(ctx, "set-option", "-p", "-t", "=lead-shop:", "@fleet_typed", fmt.Sprintf("%x", sha256.Sum256([]byte(plainMessage(text))))); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it stands there", func() bool { typed, err := d.Typed(ctx, "lead-shop", text); return err == nil && typed == TypedStands })
	var pasted atomic.Bool
	err := d.Say(ctx, "lead-shop", text, func() error {
		keys("Enter")
		for end := time.Now().Add(10 * time.Second); strings.Contains(screen(), text) && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		}
		go func() {
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
				if strings.Contains(screen(), text) {
					pasted.Store(true)
					return
				}
			}
		}()
		return nil
	})
	time.Sleep(200 * time.Millisecond)
	if pasted.Load() {
		t.Errorf("it was pasted again (%v)", err)
	}
}
