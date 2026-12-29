package memory

import (
	"context"
	"errors"
	"testing"
)

// What changes facts in passing leaves a how-to alone, saved or still queued.
func TestAHowtoChangesOnlyByBeingToldAgainAsOne(t *testing.T) {
	ctx := WithSource(context.Background(), Internal("test"))
	for _, saved := range []bool{true, false} {
		r := howtoRig(t, nil)
		handle := r.howto(deployHowto(), Internal("test")).ID
		if saved {
			r.settle()
			handle = deployPath
		}
		refused := func(what string, err error) {
			t.Helper()
			if he := (*HowtoError)(nil); !errors.As(err, &he) {
				t.Errorf("saved %v: %s: %v", saved, what, err)
			}
		}
		_, err := r.m.Correct(WithEveryMemory(ctx), handle, "Kestrel is deployed by hand now.")
		refused("Correct", err)
		if saved {
			_, err = r.m.Correct(WithEveryMemory(ctx), handle+"#steps", "Kestrel is deployed by hand now.")
			refused("Correct a section", err)
			_, err = r.m.ReplaceFact(WithEveryMemory(ctx), handle, r.st.doc(deployPath), fact("kestrel", "Kestrel is deployed by hand now."))
			refused("ReplaceFact", err)
		}
		// A decider that would replace whatever it is shown.
		d := &decider{verdict: VerdictUpdates, p: 1}
		r.m.reconcile, r.m.reconcileCfg = d, ReconcileConfig{Merge: true}
		if _, err := r.m.Save(ctx, fact("kestrel", "Deploy Kestrel to staging: run make image, push it, run kestrelctl rollout staging.")); err != nil {
			t.Fatal(err)
		}
		for _, c := range d.shown {
			if r.m.HoldsHowto(c.ID) {
				t.Errorf("saved %v: the reconciler was shown %s", saved, c.ID)
			}
		}
		r.settle()
		if got := parseHowto(r.st.doc(deployPath)); len(got.Steps) != len(deployHowto().Steps) {
			t.Errorf("saved %v: the how-to is now:\n%s", saved, r.st.doc(deployPath))
		}
	}
}

func TestAHowtoIsForgottenByItsHandle(t *testing.T) {
	ctx := context.Background()
	r := howtoRig(t, nil)
	queued := r.howto(deployHowto(), Internal("test")).ID
	if !r.m.HoldsHowto(queued) || !r.m.HowtoNamed(ctx, queued, "deploy  Kestrel to staging") {
		t.Error("a queued how-to is not known by its handle and name")
	}
	r.settle()
	if !r.m.HowtoNamed(ctx, deployPath, "Deploy Kestrel to staging") || r.m.HowtoNamed(ctx, deployPath, "Kestrel") {
		t.Error("a how-to is not known by its whole name alone")
	}
	if r.m.HoldsHowto("facts/context/kestrel.md") {
		t.Error("a fact counts as a how-to")
	}
	if ok, err := r.m.ForgetFact(WithEveryMemory(ctx), deployPath); err != nil || !ok {
		t.Fatal(ok, err)
	}
	r.settle()
	if got := r.skills(); len(got) != 0 {
		t.Errorf("still there: %v", got)
	}
}
