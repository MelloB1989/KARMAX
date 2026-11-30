package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/resources"
)

// The blocks' sizes on a sample turn, with the real rule, for the record.
func TestSampleTurnBlockSizes(t *testing.T) {
	f := sampleFacts()
	f.Rule = resources.HeavyWorkRule
	self := formatSelf(f, "Ram", 64)
	if len(self) > selfBlockCap || !strings.Contains(self, resources.HeavyWorkRule) {
		t.Fatalf("self block %d characters:\n%s", len(self), self)
	}
	now := time.Now()
	news := formatNews(Digest{Source: "tech-news", Text: strings.Repeat("One tight line of news, with its source. ", 20), At: now.Add(-3 * time.Hour)}, true, now)
	where := formatWhereabouts(Location{Lat: 17.385, Lon: 78.4867, AccuracyM: 25, Label: "Office", Device: "phone", At: now.Add(-40 * time.Minute)}, now)
	t.Logf("sample turn: self=%d news=%d whereabouts=%d characters", len(self), len(news), len(where))
}
