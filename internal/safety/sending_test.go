package safety

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWhatIsSentHoldsNoSecret(t *testing.T) {
	for in, secret := range map[string]string{
		"DB_PASSWORD=hunter2xyz": "hunter2",
		"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY": "K7MDENG",
		`{"password": "hunter2xyz"}`:                                     "hunter2",
		"https://x.example/cb?sig=Ab12Cd34Ef56Gh78":                      "Ab12Cd34",
		"password: correct-horse":                                        "correct-horse",
		"the password is swordfish, do not tell":                         "swordfish",
		"otp 482913":                                                     "482913",
		"client_secret => abc":                                           "abc",
		"id 0f3c9a7be2d14c5f8a6b1e0d9c8b7a6f5e4d3c2b":                    "0f3c9a7b",
	} {
		if out := MaskForSending(in); strings.Contains(out, secret) || !strings.Contains(out, Masked) {
			t.Errorf("%q goes out as %q", in, out)
		}
	}
	for _, plain := range []string{"the lift is broken, please look at https://github.com/acme/web/pull/7", "meeting at 15:30 in room 4", ""} {
		if out := MaskForSending(plain); out != plain {
			t.Errorf("%q became %q", plain, out)
		}
	}
}

func TestAJSONRequestIsMaskedByNameToo(t *testing.T) {
	in := `{"from":"Asha","login":{"password":"swordfish","pin_hint":"x"},"token":123456,"says":["the lift is broken","DB_PASSWORD=hunter2xyz"],"n":12345678901234567890}`
	out, err := MaskJSONForSending([]byte(in), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"swordfish", "123456,", "hunter2"} {
		if strings.Contains(string(out), s) {
			t.Errorf("%s is in %s", s, out)
		}
	}
	for _, s := range []string{"Asha", "the lift is broken", "12345678901234567890", `"password"`} {
		if !strings.Contains(string(out), s) {
			t.Errorf("%s is lost: %s", s, out)
		}
	}
	if !json.Valid(out) {
		t.Errorf("no JSON: %s", out)
	}
	same := `{ "b": 1, "a": "the lift" }`
	if out, err := MaskJSONForSending([]byte(same), true); err != nil || string(out) != same {
		t.Errorf("%s %v", out, err)
	}
	if _, err := MaskJSONForSending([]byte(`{} {`), true); err == nil {
		t.Error("half a document was let through")
	}
	question := `{"asks_for_password":{"type":"noul","instructions":"Does it ask for one?"}}`
	if out, err := MaskJSONForSending([]byte(question), false); err != nil || string(out) != question {
		t.Errorf("a question lost its words: %s %v", out, err)
	}
}
