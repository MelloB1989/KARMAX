package runtime

import (
	"context"
	"fmt"
	"time"

	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/selfcare"
	"go.uber.org/zap"
)

// openReflex makes the one client of the decision model and the gate all its
// paid calls pass.
func (rt *KarmaxRuntime) openReflex() (err error) {
	log := rt.log.Named("reflex")
	limits, err := jevgate.LimitsFromEnv()
	if err != nil {
		log.Error("KARMAX_JEV_DAILY cannot be read; a safe limit holds until it is put right", zap.Int64("calls_a_day", limits.Calls), zap.Error(err))
	}
	rt.jev = jevgate.New(rt.store, jevgate.Options{Limits: limits, Tell: rt.tellOutage, Log: log,
		Heard: func(err error) { selfcare.Called(decisionModel, err) }})
	if rt.reflex, err = reflex.New(rt.cfg.Reflex, log); err != nil {
		return fmt.Errorf("reflex: %w", err)
	}
	rt.reflex.SetGate(rt.jev)
	return nil
}

const jevLimitTitle = "KARMAX_JEV_DAILY cannot be read"

// sayJevLimit tells the operator of a daily limit they wrote that is not kept.
func (rt *KarmaxRuntime) sayJevLimit() {
	limits, err := jevgate.LimitsFromEnv()
	if err == nil {
		return
	}
	if err := rt.tellOperator(jevLimitTitle, fmt.Sprintf("%v. Until then the limit is %d calls a day.", err, limits.Calls)); err != nil {
		rt.log.Error("could not tell the operator that KARMAX_JEV_DAILY cannot be read", zap.Error(err))
	}
}

func (rt *KarmaxRuntime) startJev(ctx context.Context) {
	rt.sayJevLimit()
	if rt.api != nil {
		rt.api.SetJev(rt.jev.Status)
	}
	go rt.jev.Run(ctx)
}

// tellOutage says once that the decision model refuses the account or has been
// silent for an hour, and once that it answers again. It waits for the end of
// the operator's quiet hours. With the self-check on, a bill to pay is that
// one's to tell, and that it is paid: it hears of every call (selfcare.Called)
// and would say it a second time.
func (rt *KarmaxRuntime) tellOutage(_ context.Context, o jevgate.Outage) error {
	if o.Reason == jevgate.NoCredits && rt.selfcare != nil && rt.selfcare.checker != nil {
		return nil
	}
	if rt.policy.InQuiet(time.Now()) {
		return selfcare.ErrLater
	}
	at := func(t time.Time) string { return t.Local().Format("2 Jan 15:04") }
	if !o.Until.IsZero() {
		return rt.tellOperator("The decision model answers again, since "+at(o.Until),
			"It had stopped on "+at(o.Since)+": "+o.Reason+". What was missed is looked at again.")
	}
	return rt.tellOperator("KARMAX needs you: the decision model has not worked since "+at(o.Since),
		"The reason: "+o.Reason+". Until that is put right, events are sorted by plain facts only and messages are handled without its judgement.")
}
