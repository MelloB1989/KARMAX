package server

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// A message that bob filed under the release before (no maySteer) and that still waits.
func TestR24WaitingMessageOfAnother(t *testing.T) {
	d := &seenDocker{}
	m, man, _, _ := newPodRigWith(t, podGroups, func(p *devpods.Manager) {
		d.dockerCLI, p.Docker = p.Docker, d
		p.Own = func(string) devpods.Own { return devpods.OwnYes }
		p.Login = func(a string) string { return "MADE-UP-TOKEN-OF-" + devpods.OwnerOf(a) }
	})
	id := m.chat(adaIP, `{"profile":"dev"}`).ID
	if _, err := man.Send(id, "BOBS-OLD-WORDS", agentchat.Writer{Login: "bob@example.com", Person: who.Person{}}, "", time.Now(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if d.has("BOBS-OLD-WORDS") {
			t.Logf("ran in ada's devpod; her token there: %v", d.has("STDIN MADE-UP-TOKEN-OF-ada@example.com"))
			return
		}
	}
	t.Log("did not run")
}

func TestR24UploadToAnothersDevpodChat(t *testing.T) {
	m, _, _, _ := newPodRigWith(t, podGroups, nil)
	id := m.chat(adaIP, `{"profile":"dev"}`).ID
	rec := m.do(bobIP, "POST", "/v1/files", `{"chat":"`+id+`","name":"a.txt","size":3,"type":"text/plain"}`)
	t.Logf("bob's upload: %d %s", rec.Code, rec.Body)
}
