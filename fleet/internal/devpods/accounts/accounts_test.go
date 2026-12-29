package accounts

import (
	"fmt"
	"sync"
	"testing"
)

func six() []Account {
	var as []Account
	for i := range 6 {
		as = append(as, Account{Name: fmt.Sprintf("acct-%d", i+1), WeekRoom: float64(10 + i)})
	}
	return as
}

// Twelve chats that start at one moment on six accounts are two on each, and the thirteenth waits.
func TestTwelveAtOnce(t *testing.T) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	open, begin := map[string]int{}, make(chan struct{})
	for range 12 {
		wg.Go(func() {
			<-begin
			mu.Lock()
			defer mu.Unlock()
			name, place := Pick(six(), open, 2)
			if name == "" || place != 0 {
				t.Errorf("Pick = %q, %d with %v", name, place, open)
			}
			open[name]++
		})
	}
	close(begin)
	wg.Wait()
	if len(open) != 6 {
		t.Fatalf("on %d accounts: %v", len(open), open)
	}
	for a, n := range open {
		if n != 2 {
			t.Errorf("%s has %d", a, n)
		}
	}
	for want := 1; want <= 2; want++ { // the 13th, the 14th
		if name, place := Pick(six(), open, 2); name != "" || place != want {
			t.Errorf("Pick = %q, %d, want place %d", name, place, want)
		}
		open[""]++
	}
	open["acct-3"]--
	if name, place := Pick(six(), open, 2); name != "acct-3" || place != 0 {
		t.Errorf("after one ended: %q, %d", name, place)
	}
}

func TestPick(t *testing.T) {
	bad := []Account{{Name: "a", WeekRoom: 99, Reserved: true}, {Name: "b", WeekRoom: 99, Limited: true},
		{Name: "c", WeekRoom: 99, SignedOut: true}, {Name: "d", WeekRoom: 99, SetAside: true}, {WeekRoom: 99}}
	good := []Account{{Name: "f", WeekRoom: 5}, {Name: "e", WeekRoom: 5}, {Name: "g", WeekRoom: 3}}
	for _, c := range []struct {
		what  string
		as    []Account
		open  map[string]int
		per   int
		name  string
		place int
	}{
		{"none that may not be used", bad, nil, 2, "", 1},
		{"not even beside a good one with less room", append(bad, Account{Name: "z"}), nil, 2, "z", 0},
		{"the most room", []Account{{Name: "a", WeekRoom: 1}, {Name: "b", WeekRoom: 2}}, nil, 2, "b", 0},
		{"the most room, though it has one", []Account{{Name: "a", WeekRoom: 1}, {Name: "b", WeekRoom: 2}}, map[string]int{"b": 1}, 2, "b", 0},
		{"of equals the first name", good, nil, 2, "e", 0},
		{"of equals the fewest devpods", good, map[string]int{"e": 1}, 2, "f", 0},
		{"a full one is passed over", good, map[string]int{"e": 2, "f": 2}, 2, "g", 0},
		{"the default is two", good[:1], map[string]int{"f": 1}, 0, "f", 0},
		{"and not three", good[:1], map[string]int{"f": 2}, 0, "", 1},
		{"no accounts", nil, map[string]int{"": 3}, 2, "", 4},
	} {
		if name, place := Pick(c.as, c.open, c.per); name != c.name || place != c.place {
			t.Errorf("%s: %q, %d, want %q, %d", c.what, name, place, c.name, c.place)
		}
	}
	if got := Only(good, []string{"g", "x"}); len(got) != 1 || got[0].Name != "g" {
		t.Errorf("Only = %v", got)
	}
	if got := Only(good, nil); len(got) != 3 {
		t.Errorf("Only without names = %v", got)
	}
}
