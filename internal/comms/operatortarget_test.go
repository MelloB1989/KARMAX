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
		// With nothing configured there is no better answer than before.
		"nothing is configured": {
			func(*Manager) {},
			map[string]bool{outsider: false, second: true},
		},
		"nothing is configured, and the sender decides": {
			func(m *Manager) { m.RequireOperatorChat() },
			map[string]bool{outsider: true},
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
