package toolscope

import "testing"

func TestAnotherCircleIsOfferedOnlyWhatItCouldBeAllowed(t *testing.T) {
	Set(Rules{People: true, Config: Config{SharedAccounts: []string{"company"}}})
	t.Cleanup(func() { Set(Rules{}) })
	for name, want := range map[string]bool{
		"memory.retrieve":       true,
		"comms.send":            true,
		"whatsapp.read":         true,
		"google.mail.read":      true,
		"shell.exec":            false,
		"file.read":             false,
		"http.request":          false,
		"browser":               false,
		"gmail.read":            false,
		"github.read@company":   true,
		"github.read@personal":  false,
		"whatsapp_list_chats":   false,
		"profile_read":          false,
		"a.tool.nobody.classed": false,
	} {
		if got := Offered(name); got != want {
			t.Errorf("%s offered: %v, want %v", name, got, want)
		}
	}
}
