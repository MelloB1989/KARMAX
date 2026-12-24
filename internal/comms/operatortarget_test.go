package comms

import "testing"

func TestWhoeverWroteLastIsNotTheOperator(t *testing.T) {
	const op, second, outsider = "15550001111@s.whatsapp.net", "15550003333@s.whatsapp.net", "15550002222@s.whatsapp.net"
	for name, c := range map[string]struct {
		configure func(*Manager)
		told      map[string]bool // target -> the operator is told of the send
	}{
		"an operator chat is configured": {
			func(m *Manager) { m.SetOperatorChats("wa", []string{op, second}) },
			map[string]bool{op: false, second: false, outsider: true, "": false},
		},
		"an operator target is registered": {
			func(m *Manager) { m.RegisterOperatorTarget(op) },
			map[string]bool{op: false, outsider: true},
		},
		"another id of the operator's": {
			func(m *Manager) {
				m.SetOperatorChats("wa", []string{op})
				m.SetOperatorAccounts(func(t string) bool { return t == "1000@lid" })
			},
			map[string]bool{"1000@lid": false, outsider: true},
		},
		"nothing is configured": {
			func(*Manager) {},
			map[string]bool{outsider: true, second: true, "": false},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAlertRig(t)
			wa := newFakeChannel("wa", "whatsapp")
			if err := r.mgr.Register(wa, "nexus"); err != nil {
				t.Fatal(err)
			}
			c.configure(r.mgr)
			var told []string
			r.mgr.SetProactiveNotifier(func(target, _ string) { told = append(told, target) })
			if err := r.mgr.StartAll(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.receive(t, wa, "m1", outsider, outsider)
			for target, want := range c.told {
				told = nil
				if err := r.mgr.SendFrom(ProducerLoop, "wa", target, "hello "+target); err != nil {
					t.Fatal(err)
				}
				if got := len(told) == 1; got != want {
					t.Errorf("%q: told %v, want %v", target, got, want)
				}
			}
		})
	}
}

// The text of an id is somebody else's on another channel.
func TestATargetIsTheOperatorsOnlyOnItsChannel(t *testing.T) {
	r := newAlertRig(t)
	for _, ch := range []*fakeChannel{newFakeChannel("wa", "whatsapp"), newFakeChannel("teams", "webhook:teams")} {
		if err := r.mgr.Register(ch, "nexus"); err != nil {
			t.Fatal(err)
		}
	}
	r.mgr.RegisterOperatorTarget("15550001111")
	r.mgr.SetOperatorChats("teams", []string{"19:aaaa@thread.v2"})
	for _, c := range []struct {
		channel, target string
		want            bool
	}{
		{"wa", "15550001111:7@s.whatsapp.net", true},
		{"teams", "15550001111:bbbb", false},
		{"teams", "19:aaaa@thread.v2", true},
		{"teams", "19:bbbb@thread.v2", false},
	} {
		if got := r.mgr.isOperatorTarget(c.channel, c.target); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.channel, c.target, got, c.want)
		}
	}
}
