package lan

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// tailnet is a fake Tailscale that counts what it is asked.
type tailnet struct {
	mu     sync.Mutex
	login  string
	tagged bool
	err    error
	asked  atomic.Int32
	hold   chan struct{} // when not nil, Ask waits for it
}

func (f *tailnet) ask(ctx context.Context, device string) (string, bool, error) {
	f.asked.Add(1)
	if f.hold != nil {
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.login, f.tagged, f.err
}

func (f *tailnet) set(login string, tagged bool, err error) {
	f.mu.Lock()
	f.login, f.tagged, f.err = login, tagged, err
	f.mu.Unlock()
}

// clock is a fake clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func proverFor(t *testing.T) (*Prover, *tailnet, *clock, Device, string) {
	path := filepath.Join(t.TempDir(), "d.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	d := device(t, "nA", "alice@example.com")
	if err := s.Give(d); err != nil {
		t.Fatal(err)
	}
	f := &tailnet{login: "alice@example.com"}
	c := &clock{t: time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)}
	return &Prover{Store: s, Ask: f.ask, Now: c.now}, f, c, d, path
}

func TestProverStillAndCached(t *testing.T) {
	p, f, c, d, _ := proverFor(t)
	ctx := context.Background()
	if err := p.Check(ctx, d); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.Store.Get("nA"); !got.Proved.Equal(c.now()) {
		t.Fatalf("proved %v, want %v", got.Proved, c.now())
	}
	for range 5 {
		c.add(5 * time.Second)
		if err := p.Check(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.asked.Load(); n != 1 {
		t.Fatalf("asked %d times within 30s, want 1", n)
	}
	c.add(6 * time.Second)
	if err := p.Check(ctx, d); err != nil {
		t.Fatal(err)
	}
	if n := f.asked.Load(); n != 2 {
		t.Fatalf("asked %d times after 31s, want 2", n)
	}
}

func TestProverTailscaleSilent(t *testing.T) {
	p, f, c, d, path := proverFor(t)
	ctx := context.Background()
	if err := p.Check(ctx, d); err != nil {
		t.Fatal(err)
	}
	f.set("", false, errors.New("Tailscale is not running"))
	// A restart: a new store from the file, a new prover.
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	p = &Prover{Store: s, Ask: f.ask, Now: c.now}
	d, _ = s.Get("nA")
	c.add(6 * 24 * time.Hour)
	if err := p.Check(ctx, d); err != nil {
		t.Fatalf("day 6: %v", err)
	}
	c.add(2 * 24 * time.Hour)
	err = p.Check(ctx, d)
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("day 8: %v", err)
	}
	if _, ok := s.Get("nA"); !ok {
		t.Fatal("Tailscale's silence dropped the key")
	}
	// Tailscale answers again: in at once, without waiting for a new day.
	f.set("alice@example.com", false, nil)
	c.add(AskEvery)
	if err := p.Check(ctx, d); err != nil {
		t.Fatalf("Tailscale back: %v", err)
	}
}

func TestProverGone(t *testing.T) {
	for name, set := range map[string]func(*tailnet){
		"other login": func(f *tailnet) { f.set("bob@example.com", false, nil) },
		"tagged":      func(f *tailnet) { f.set("alice@example.com", true, nil) },
		"no device":   func(f *tailnet) { f.set("", false, ErrNoDevice) },
	} {
		t.Run(name, func(t *testing.T) {
			p, f, c, d, path := proverFor(t)
			ctx := context.Background()
			if err := p.Check(ctx, d); err != nil {
				t.Fatal(err)
			}
			c.add(AskEvery)
			set(f)
			err := p.Check(ctx, d)
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("not refused: %v", err)
			}
			if _, ok := p.Store.Get("nA"); ok {
				t.Fatal("the key was not dropped")
			}
			if s, _ := OpenStore(path); len(s.All()) != 0 {
				t.Fatal("the key was not dropped from the file")
			}
			// The refusal stays, even when Tailscale changes its mind within 30s.
			f.set("alice@example.com", false, nil)
			c.add(AskEvery - time.Second)
			if err := p.Check(ctx, d); !errors.Is(err, ErrRefused) {
				t.Fatalf("cached refusal: %v", err)
			}
			if n := f.asked.Load(); n != 2 {
				t.Fatalf("asked %d times, want 2", n)
			}
		})
	}
}

func TestProverCachedRefusal(t *testing.T) {
	p, f, c, d, _ := proverFor(t)
	ctx := context.Background()
	f.set("bob@example.com", false, nil)
	if err := p.Check(ctx, d); !errors.Is(err, ErrRefused) {
		t.Fatal(err)
	}
	// Given in again for the same device: the cached answer still refuses
	// for 30 seconds, and drops the new key too.
	if err := p.Store.Give(d); err != nil {
		t.Fatal(err)
	}
	c.add(29 * time.Second)
	if err := p.Check(ctx, d); !errors.Is(err, ErrRefused) {
		t.Fatalf("within 30s: %v", err)
	}
	if n := f.asked.Load(); n != 1 {
		t.Fatalf("asked %d times", n)
	}
}

func TestProverSharesOneAsk(t *testing.T) {
	p, f, _, d, _ := proverFor(t)
	f.hold = make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- p.Check(context.Background(), d)
		}()
	}
	for f.asked.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	close(f.hold)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := f.asked.Load(); n != 1 {
		t.Fatalf("asked %d times, want 1", n)
	}
}

func TestProverWaiterGivesUp(t *testing.T) {
	p, f, _, d, _ := proverFor(t)
	f.hold = make(chan struct{})
	first := make(chan error)
	go func() { first <- p.Check(context.Background(), d) }()
	for f.asked.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := p.Check(ctx, d); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter: %v", err)
	}
	close(f.hold)
	if err := <-first; err != nil {
		t.Fatalf("the one that asked: %v", err)
	}
}

func TestProverKeyNotGiven(t *testing.T) {
	p, f, _, d, _ := proverFor(t)
	other := device(t, "nZ", "alice@example.com")
	if err := p.Check(context.Background(), other); !errors.Is(err, ErrRefused) {
		t.Fatal(err)
	}
	stale := d
	stale.Key = other.Key
	if err := p.Check(context.Background(), stale); !errors.Is(err, ErrRefused) {
		t.Fatal(err)
	}
	if f.asked.Load() != 0 {
		t.Fatal("Tailscale was asked about a key not given in")
	}
}

func TestProverCancelledAskNotKept(t *testing.T) {
	p, f, _, d, _ := proverFor(t)
	ctx, cancel := context.WithCancel(context.Background())
	p.Ask = func(ctx context.Context, device string) (string, bool, error) {
		f.asked.Add(1)
		cancel()
		return "", false, ctx.Err()
	}
	if err := p.Check(ctx, d); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	p.Ask = f.ask
	if err := p.Check(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if n := f.asked.Load(); n != 2 {
		t.Fatalf("asked %d times, want 2: a cancelled ask was kept", n)
	}
}

// A proof written while the clock was ahead is no proof: it does not count
// past the 7 days, and the next proof replaces it.
func TestProverProofInTheFutureIsStale(t *testing.T) {
	p, f, c, d, _ := proverFor(t)
	if err := p.Store.Proved(d.ID, c.now().Add(365*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	d, _ = p.Store.Get(d.ID)
	f.set("", false, errors.New("tailscaled does not answer"))
	c.add(8 * 24 * time.Hour)
	if err := p.Check(context.Background(), d); err == nil {
		t.Errorf("let in on a proof dated %v at %v, Tailscale silent", d.Proved, c.now())
	}
	f.set("alice@example.com", false, nil)
	c.add(AskEvery + time.Second)
	if err := p.Check(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.Store.Get(d.ID); !got.Proved.Equal(c.now()) {
		t.Errorf("the new proof %v did not replace the future one: %v", c.now(), got.Proved)
	}
}
