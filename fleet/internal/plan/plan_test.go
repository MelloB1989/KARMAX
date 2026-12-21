package plan

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const shop = `
project: shop
base: main
specs: docs/specs
checks:
  - {name: test, run: "go test ./...", cpu: 8, mem_gb: 16, timeout: 30m}
  - {name: lint, run: "golangci-lint run"}
risky: ["migrations/**", "internal/auth/**"]
skills: [go-service]
milestones:
  - id: m2
    title: Cart and checkout
    contract: docs/contracts/cart.md
    tasks:
      - {id: m2-cart, title: Cart service, brief: docs/tasks/m2-cart.md, skills: [postgres]}
      - {id: m2-checkout, title: Checkout flow, depends_on: [m2-cart], compute: {cpu: 8}}
`

// The design doc's example plan imports whole: milestones, tasks, skills, compute, links and settings.
func TestTheDesignDocsPlanParses(t *testing.T) {
	p, s, err := Parse([]byte(shop), "c1")
	if err != nil {
		t.Fatal(err)
	}
	if p.Commit != "c1" || len(p.Milestones) != 1 || p.Milestones[0].Contract != "docs/contracts/cart.md" || p.Milestones[0].Ord != 1 {
		t.Fatalf("milestones: %+v", p)
	}
	if len(p.Tasks) != 2 || p.Tasks[0].Brief != "docs/tasks/m2-cart.md" || strings.Join(p.Tasks[0].Skills, ",") != "go-service,postgres" {
		t.Fatalf("tasks: %+v", p.Tasks)
	}
	if c, err := ReadCompute(p.Tasks[1].Compute); err != nil || c.CPU != 8 {
		t.Fatalf("compute %q: %+v %v", p.Tasks[1].Compute, c, err)
	}
	if len(p.Depends) != 1 || p.Depends[0] != (ledger.TaskLink{Src: "m2-checkout", Dst: "m2-cart", Kind: ledger.LinkDependsOn}) {
		t.Fatalf("depends: %+v", p.Depends)
	}
	got, err := ReadSettings(p.Settings)
	if err != nil || got.Project != "shop" || len(got.Checks) != 2 || got.Checks[0].Timeout != 30*time.Minute || len(got.Risky) != 2 || s.Specs != "docs/specs" {
		t.Fatalf("settings %s: %+v %v", p.Settings, got, err)
	}
}

// A plan is refused for unknown dependencies, duplicate ids, cycles and unknown keys.
func TestABadPlanIsRefusedWithItsReason(t *testing.T) {
	for name, c := range map[string]struct{ yaml, want string }{
		"unknown dependency":  {`milestones: [{id: m1, tasks: [{id: a, depends_on: [z]}]}]`, `depends_on "z": no such task`},
		"duplicate task":      {`milestones: [{id: m1, tasks: [{id: a}]}, {id: m2, tasks: [{id: a}]}]`, `task "a" twice`},
		"duplicate milestone": {`milestones: [{id: m1}, {id: m1}]`, `milestone "m1" twice`},
		"cycle":               {`milestones: [{id: m1, tasks: [{id: a, depends_on: [c]}, {id: b, depends_on: [a]}, {id: c, depends_on: [b]}]}]`, `loop: a -> c -> b -> a`},
		"self":                {`milestones: [{id: m1, tasks: [{id: a, depends_on: [a]}]}]`, `loop: a -> a`},
		"unknown key":         {`milestones: [{id: m1, taks: []}]`, `taks`},
		"bad id":              {`milestones: [{id: "m 1"}]`, `id "m 1"`},
		"check without run":   {`checks: [{name: test}]`, `needs name and run`},
	} {
		if _, _, err := Parse([]byte(c.yaml), ""); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// An empty file is an empty plan.
func TestAnEmptyPlanIsEmpty(t *testing.T) {
	p, _, err := Parse(nil, "c0")
	if err != nil || len(p.Tasks) != 0 || p.Commit != "c0" {
		t.Fatalf("%+v %v", p, err)
	}
}

// Every ring of waits is found once, from its smallest member.
func TestCyclesFindsEachRingOnce(t *testing.T) {
	got := Cycles(map[string][]string{"b": {"c"}, "c": {"a", "d"}, "a": {"b"}, "d": {"d"}, "e": {"a"}})
	if len(got) != 2 || strings.Join(got[0], ",") != "a,b,c" || strings.Join(got[1], ",") != "d" {
		t.Fatalf("%v", got)
	}
}
