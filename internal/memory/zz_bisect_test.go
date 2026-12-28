package memory

import (
	"fmt"
	"os"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory/company90"
)

func TestZZBisect(t *testing.T) {
	for _, name := range []string{"none", "link", "distinct", "nearrep", "oneplace", "acted", "all"} {
		off := map[string]Rules{"none": 0, "link": RuleLinkBySubject, "distinct": RuleDistinctValues, "nearrep": RuleNearRepeat, "oneplace": RuleOnePlace, "acted": RuleClaimActed,
			"all": RuleLinkBySubject | RuleDistinctValues | RuleNearRepeat | RuleOnePlace | RuleClaimActed}[name]
		for _, seed := range []uint64{6, 7} {
			t.Run(fmt.Sprint(name, seed), func(t *testing.T) {
				os.Setenv("COMPANY90_WANT", t.TempDir()+"/w")
				run := live90(t, seed, FactsTold, off, company90.Faults{})
				fmt.Printf("BISECT %-9s %d required %s\n", name, seed, required(run))
			})
		}
	}
}
