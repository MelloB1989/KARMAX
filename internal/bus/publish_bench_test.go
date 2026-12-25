package bus

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// What asking whether the router has read past each published event adds to
// a publish, alone and with 20 publishers, while the router reads them.
func BenchmarkPublish(b *testing.B) {
	for _, publishers := range []int{1, 20} {
		for _, asks := range []bool{false, true} {
			name := "plain"
			if asks {
				name = "passed"
			}
			b.Run(name+"/"+map[int]string{1: "alone", 20: "20 publishers"}[publishers], func(b *testing.B) {
				s, err := store.New(filepath.Join(b.TempDir(), "k.db"), zap.NewNop())
				if err != nil {
					b.Fatal(err)
				}
				defer s.Close()
				l := NewLog(s, store.DefaultWorkspace, zap.NewNop())
				ctx, stop := context.WithCancel(context.Background())
				defer stop()
				l.Consume(ctx, "router", []EventKind{EventCommsMessage}, func(context.Context, Event) error { return nil })
				if asks {
					l.OnPublish(func(e Event) { l.Passed("router", e.Seq) })
				}
				b.ResetTimer()
				var wg sync.WaitGroup
				for p := 0; p < publishers; p++ {
					n := b.N / publishers
					if p == 0 {
						n += b.N % publishers
					}
					wg.Add(1)
					go func() {
						defer wg.Done()
						for i := 0; i < n; i++ {
							if err := l.Publish(NewEvent(EventCommsMessage, "agent", map[string]any{"i": i})); err != nil {
								b.Error(err)
								return
							}
						}
					}()
				}
				wg.Wait()
			})
		}
	}
}

// Passed alone, for a subscriber running here and for one known only by what
// it recorded.
func BenchmarkPassed(b *testing.B) {
	for _, here := range []bool{true, false} {
		name := "recorded"
		if here {
			name = "running here"
		}
		b.Run(name, func(b *testing.B) {
			s, err := store.New(filepath.Join(b.TempDir(), "k.db"), zap.NewNop())
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			l := NewLog(s, store.DefaultWorkspace, zap.NewNop())
			if err := s.SetConsumerOffset("router", store.DefaultWorkspace, 5); err != nil {
				b.Fatal(err)
			}
			if here {
				l.readTo("router", 5)
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if !l.Passed("router", 3) {
					b.Fatal("not passed")
				}
			}
		})
	}
}
