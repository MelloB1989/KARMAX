package agent

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
)

// A webhook's headline says, in a few quoted words of its own, which job it is
// about, not only the route it came in by; a secret in it is masked.
func TestAWebhookHeadlineSaysWhatItIsAbout(t *testing.T) {
	long := "Nightly build of pc2 failed at step seven of twelve while linking the release binaries for every platform"
	for name, c := range map[string]struct{ body, want, not string }{
		"subject":     {`{"subject":"Invoice 42 is overdue","from":"ram@example.com"}`, `webhook.fired fleet: “Invoice 42 is overdue”`, ""},
		"nested task": {`{"event":"done","job":{"task":"rebuild the search index"}}`, `webhook.fired fleet: “rebuild the search index”`, ""},
		"first line":  {"\n  Backup of pc2 finished\nsize: 4 GB\n", `webhook.fired fleet: “Backup of pc2 finished”`, ""},
		"clipped":     {`{"title":"` + long + `"}`, `webhook.fired fleet: “Nightly build of pc2 failed at step seven of twelve…”`, ""},
		"secret":      {`{"subject":"the portal password is Tr0ub` + `4dor&3 now"}`, "webhook.fired fleet: “", "4dor&3"},
		"nothing":     {`{"id":7,"ok":true}`, "webhook.fired fleet", "“"},
		"empty":       {"", "webhook.fired fleet", "“"},
		"bad json":    {`{"subject": "half`, "webhook.fired fleet", "“"},
	} {
		t.Run(name, func(t *testing.T) {
			e := bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"route": "fleet", "body": c.body, "method": "POST"})
			got := eventHeadline(e)
			if !strings.HasPrefix(got, c.want) || (c.want == "webhook.fired fleet" && got != c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
			if c.not != "" && strings.Contains(got, c.not) {
				t.Errorf("%q is in %q", c.not, got)
			}
		})
	}
}
