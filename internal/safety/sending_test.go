package safety

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWhatIsSentHoldsNoSecret(t *testing.T) {
	for in, secret := range map[string]string{
		"DB_PASSWORD=hunter2xyz": "hunter2",
		"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY":              "K7MDENG",
		`{"password": "hunter2xyz"}`:                                                  "hunter2",
		"https://x.example/cb?sig=Ab12Cd34Ef56Gh78":                                   "Ab12Cd34",
		"password: correct-horse":                                                     "correct-horse",
		"the password is swordfish, do not tell":                                      "swordfish",
		"tool --password hunter2xyz --force":                                          "hunter2",
		"tool --db-password='hunter2xyz'":                                             "hunter2",
		"tool --token abc123":                                                         "abc123",
		"curl -u asha:hunter2xyz https://x.example":                                   "hunter2",
		"curl -su 'asha:hunter2xyz' https://x.example":                                "hunter2",
		"curl --user asha:hunter2xyz https://x.example":                               "hunter2",
		"mysql -h db -phunter2xyz shop":                                               "hunter2",
		"https://hooks.slack.com/services/T0/B0/XXXXabcd1234EFGH":                     "XXXXabcd",
		"hooks.slack.com/triggers/T0/12/words-only-here":                              "words-only",
		"<https://hooks.slack.com/workflows/T0/A0/1/abcDEF|hook>":                     "abcDEF",
		"https://discord.com/api/v10/webhooks/12/abc-DEF":                             "abc-DEF",
		`password: "correct horse battery"`:                                           "horse",
		"password is “correct horse battery”":                                         "horse",
		"password - hunter2xyz":                                                       "hunter2",
		"user asha pass hunter2xyz":                                                   "hunter2",
		"card 4242 4242 4242 4242 cvv 123":                                            "4242 4242",
		"482913 is your login code":                                                   "482913",
		"otp 482913":                                                                  "482913",
		"Authorization: Bearer abc123":                                                "abc123",
		`curl -H "authorization: Basic YTpi" https://x.example`:                       "YTpi",
		`{"Authorization": "Token hunter2"}`:                                          "hunter2",
		"Authorization: hunter2":                                                      "hunter2",
		"redis-cli -h db -a swordfish ping":                                           "swordfish",
		"docker login -u asha -p swordfish r.example":                                 "swordfish",
		"docker --context x login r.example -pswordfish":                              "swordfish",
		"htpasswd -b .htpasswd asha swordfish":                                        "swordfish",
		"htpasswd -c -b -C 10 .htpasswd asha 'swordfish'":                             "swordfish",
		"htpasswd -nbB asha swordfish":                                                "swordfish",
		"htpasswd -n -b asha swordfish":                                               "swordfish",
		"https://acme.webhook.office.com/webhookb2/ab-cd@ef/IncomingWebhook/words/gh": "words",
		"https://outlook.office.com/webhook/ab-cd/IncomingWebhook/words":              "words",
		"tool --password -swordfish":                                                  "swordfish",
		"tool --password=--swordfish":                                                 "swordfish",
		"client_secret => abc":                                                        "abc",
		"id 0f3c9a7be2d14c5f8a6b1e0d9c8b7a6f5e4d3c2b":                                 "0f3c9a7b",
	} {
		if out := MaskForSending(in); strings.Contains(out, secret) || !strings.Contains(out, Masked) {
			t.Errorf("%q goes out as %q", in, out)
		}
	}
	for _, plain := range []string{"the lift is broken, please look at https://github.com/acme/web/pull/7", "meeting at 15:30 in room 4", "",
		"run it with --token-file and --password-stdin", "sort -u a:b.txt is no login", "use --pass-through", "8 is the code owner's number",
		"docker run -u 1000:1000 is by id", "see https://slack.com/services/x",
		"docker run -p 8080:80 web", "tool --password --force", "docker login --password-stdin r.example", "redis-cli --askpass ping",
		"htpasswd -c .htpasswd asha", "authorization is needed for it", "see https://outlook.office.com/mail/inbox"} {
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

func TestCommandsGiveAwayNoPassword(t *testing.T) {
	for _, in := range []string{"PGPASSWORD=correcthorse pg_dump", "export KESTREL_TOKEN='correcthorse'", "mysql -u root -pcorrecthorse shop",
		"curl -u asha:correcthorse https://x.example", "sshpass -p correcthorse ssh pc2", "redis-cli -a correcthorse ping",
		"docker login -p correcthorse r.example", "htpasswd -nb asha correcthorse", "curl -H 'Authorization: Bearer correcthorse' https://x.example",
		"curl -d hi https://acme.webhook.office.com/webhookb2/correcthorse", "tool --password correcthorse", "MYSQL_PWD=correcthorse mysql"} {
		if out := MaskCommands(in); strings.Contains(out, "correcthorse") || !strings.Contains(out, Masked) {
			t.Errorf("%q becomes %q", in, out)
		}
	}
	for _, plain := range []string{"PGPASSWORD=$DB_PASS pg_dump", "tool --token-file ~/.token", "curl -u asha:<password> https://x.example",
		"mysql -h db -p shop", "ssh -p 2222 pc2", "MAX_TOKENS=100 run it", "docker run -u 1000:1000 is by id",
		"curl -H \"Authorization: Bearer $TOKEN\" https://x.example", "redis-cli -a $REDIS_PASS ping", "docker login -u asha -p \"$PASS\" r.example",
		"mysql --password -h db shop"} {
		if out := MaskCommands(plain); out != plain {
			t.Errorf("%q became %q", plain, out)
		}
	}
}
