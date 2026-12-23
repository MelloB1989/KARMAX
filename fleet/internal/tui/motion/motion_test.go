package motion

import (
	"image/color"
	"math"
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestEaseOut(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, want float64 }{{-1, 0}, {0, 0}, {0.5, 0.875}, {1, 1}, {2, 1}} {
		if got := EaseOut(c.in); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("EaseOut(%v) = %v, want %v", c.in, got, c.want)
		}
	}
	last := 0.0
	for i := 1; i <= 100; i++ {
		if x := EaseOut(float64(i) / 100); x < last {
			t.Fatalf("EaseOut falls at %d%%", i)
		} else {
			last = x
		}
	}
}

func TestValuesReachTheirTargetAndNeverPassIt(t *testing.T) {
	t.Parallel()
	follow := map[string]func(*Set, float64) float64{
		"spring": func(s *Set, x float64) float64 { return s.Spring("k", x) },
		"ease":   func(s *Set, x float64) float64 { return s.Ease("k", x, ms(150)) },
	}
	for name, f := range follow {
		for _, c := range []struct{ from, to float64 }{{0, 100}, {100, 20}, {3, 4}} {
			s := New(true)
			s.At(t0)
			if x := f(s, c.from); x != c.from || s.Moving() {
				t.Fatalf("%s: the first target is %v, moving %v", name, x, s.Moving())
			}
			last := f(s, c.to)
			if last != c.from || !s.Moving() || s.Wait() != FrameEvery {
				t.Fatalf("%s %v→%v: set off at %v, moving %v", name, c.from, c.to, last, s.Moving())
			}
			dir := math.Copysign(1, c.to-c.from)
			for i := 10; i <= 1000; i += 10 {
				s.At(t0.Add(ms(i)))
				x := f(s, c.to)
				if (x-last)*dir < 0 || (x-c.to)*dir > 0 {
					t.Fatalf("%s %v→%v: %v after %v at %d ms", name, c.from, c.to, x, last, i)
				}
				last = x
			}
			if last != c.to || s.Moving() || s.Wait() != 0 {
				t.Errorf("%s %v→%v: rests at %v, moving %v", name, c.from, c.to, last, s.Moving())
			}
		}
	}
}

// A target pulled in while the spring is fast must not be run past.
func TestSpringRetargetedKeepsItsPlaceAndDoesNotOvershoot(t *testing.T) {
	t.Parallel()
	s := New(true)
	s.At(t0)
	s.Spring("k", 0)
	s.Spring("k", 100)
	s.At(t0.Add(ms(70)))
	x := s.Spring("k", 100)
	if y := s.Spring("k", x+1); y != x {
		t.Fatalf("a new target moved the value from %v to %v at once", x, y)
	}
	for i := 71; i < 1200; i++ {
		s.At(t0.Add(ms(i)))
		if y := s.Spring("k", x+1); y > x+1 || y < x {
			t.Fatalf("%v is outside %v–%v at %d ms", y, x, x+1, i)
		}
	}
	if s.Moving() {
		t.Error("the spring never settled")
	}
}

// The same moment gives the same value, however many frames came before.
func TestSkippedFramesChangeNothing(t *testing.T) {
	t.Parallel()
	at := func(steps ...int) float64 {
		s := New(true)
		s.At(t0)
		s.Spring("k", 0)
		s.Spring("k", 10)
		x := 0.0
		for _, n := range steps {
			s.At(t0.Add(ms(n)))
			x = s.Spring("k", 10)
		}
		return x
	}
	if a, b := at(33, 66, 99, 132), at(132); a != b {
		t.Errorf("four frames give %v, one gives %v", a, b)
	}
}

func TestRuns(t *testing.T) {
	t.Parallel()
	s := New(true)
	s.At(t0)
	if _, ok := s.Run("k"); ok {
		t.Error("a run that never began is on")
	}
	s.Start("k", ms(200))
	s.At(t0.Add(ms(50)))
	if p, ok := s.Run("k"); !ok || p != 0.25 || !s.Moving() {
		t.Errorf("at 50 of 200 ms: %v %v", p, ok)
	}
	s.At(t0.Add(ms(200)))
	if p, ok := s.Run("k"); ok || p != 1 || s.Moving() {
		t.Errorf("at its end: %v %v", p, ok)
	}
	s.Start("k", ms(200))
	s.Stop("k")
	if s.Moving() {
		t.Error("a stopped run still moves")
	}
}

func TestPhaseAsksForSlowFramesOnlyWhileDrawn(t *testing.T) {
	t.Parallel()
	s := New(true)
	s.At(t0)
	s.Draw()
	s.Phase(2 * time.Second)
	if s.Moving() || s.Wait() != AmbientEvery {
		t.Errorf("a pulse: moving %v, next frame in %v", s.Moving(), s.Wait())
	}
	s.Draw()
	if s.Wait() != 0 {
		t.Errorf("no pulse drawn, yet a frame is due in %v", s.Wait())
	}
}

func TestOffAndNilAreAtRest(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]*Set{"off": New(false), "nil": nil} {
		s.At(t0)
		s.Draw()
		s.Spring("k", 1)
		s.Start("r", time.Second)
		if x := s.Spring("k", 9); x != 9 {
			t.Errorf("%s: Spring = %v", name, x)
		}
		if x := s.Ease("e", 7, time.Second); x != 7 {
			t.Errorf("%s: Ease = %v", name, x)
		}
		if _, ok := s.Run("r"); ok || s.Phase(time.Second) != 0 || s.Moving() || s.Wait() != 0 || s.On() {
			t.Errorf("%s: something moves", name)
		}
		s.Stop("r")
		s.Reset()
	}
}

func TestFadeAndTint(t *testing.T) {
	t.Parallel()
	a, b := color.RGBA{0, 100, 200, 255}, color.RGBA{100, 0, 200, 255}
	for _, c := range []struct {
		p    float64
		want color.RGBA
	}{{0, a}, {0.5, color.RGBA{50, 50, 200, 255}}, {1, b}, {3, b}} {
		if got := Fade(a, b, c.p); got != c.want {
			t.Errorf("Fade %v = %v, want %v", c.p, got, c.want)
		}
	}
	in := "\x1b[1;38;2;0;100;200mhi\x1b[m there"
	if got := Tint(in, b, 0); got != in {
		t.Errorf("Tint 0 = %q", got)
	}
	if got, want := Tint(in, b, 0.5), "\x1b[1;38;2;50;50;200mhi\x1b[m there"; got != want {
		t.Errorf("Tint = %q, want %q", got, want)
	}
}
