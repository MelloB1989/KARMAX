package safety

import (
	"strings"
	"testing"
)

func TestMoreCommandsGiveAwayNoPassword(t *testing.T) {
	for _, in := range []string{"redis-cli -a correcthorse ping", "docker login -p correcthorse r.example", "htpasswd -nb asha correcthorse",
		"curl -H 'Authorization: Bearer correcthorse' https://x.example", "curl -d hi https://acme.webhook.office.com/webhookb2/correcthorse"} {
		if out := MaskCommands(in); strings.Contains(out, "correcthorse") || !strings.Contains(out, Masked) {
			t.Errorf("%q becomes %q", in, out)
		}
	}
	for _, plain := range []string{"curl -H \"Authorization: Bearer $TOKEN\" https://x.example", "redis-cli -a $REDIS_PASS ping",
		"docker login -u asha -p \"$PASS\" r.example", "mysql --password -h db shop"} {
		if out := MaskCommands(plain); out != plain {
			t.Errorf("%q became %q", plain, out)
		}
	}
}
