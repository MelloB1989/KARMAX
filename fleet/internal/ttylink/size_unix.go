//go:build !windows

package ttylink

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// Winch ticks when the terminal changes size (SIGWINCH).
func Winch(ctx context.Context, _ func() (int, int, bool)) <-chan struct{} {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGWINCH)
	out := make(chan struct{}, 1)
	go func() {
		defer signal.Stop(sig)
		for {
			select {
			case <-ctx.Done():
				return
			case <-sig:
				select {
				case out <- struct{}{}:
				default:
				}
			}
		}
	}()
	return out
}

// EnableVT: a Unix terminal reads escape sequences already.
func EnableVT(int) func() { return func() {} }
