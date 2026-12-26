package custom

import "testing"

// Files that were good before allow: came, with a list left empty, are good still.
func TestOldFilesWithAnEmptyListAreGood(t *testing.T) {
	for name, text := range map[string]string{
		"devices": "groups:\n  g:\n    logins: [ada@example.com]\n    devices: []\n    access: [chat.view]\n",
		"dirs":    "groups:\n  g:\n    logins: [ada@example.com]\n    dirs: []\n    access: [chat.view]\n",
		"logins":  "groups:\n  g:\n    logins:\n    devices: [nADA]\n    access: [chat.view]\n",
	} {
		if _, err := Parse("/x/customize.yaml", []byte(text)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
