package runtime

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/scheduler"
	"go.uber.org/zap"
)

const (
	oneShotsEvery = time.Hour
	// oneShotsShown bounds one notice; karmax status lists every one.
	oneShotsShown = 30
)

// startOneShots retires the one-time jobs of old that surely ran, and tells the
// operator once of those that only they can tell from yearly ones.
func (rt *KarmaxRuntime) startOneShots(ctx context.Context) {
	if rt.scheduler == nil || rt.store == nil {
		return
	}
	go func() {
		t := time.NewTicker(oneShotsEvery)
		defer t.Stop()
		for {
			if err := rt.askOneShots(rt.tellOperator); err != nil {
				rt.log.Warn("the operator was not told yet of jobs that may have been meant to run once", zap.Error(err))
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				rt.scheduler.RetireFinished()
			}
		}
	}()
}

func (rt *KarmaxRuntime) askOneShots(tell func(title, text string) error) error {
	jobs := rt.scheduler.Unasked()
	if len(jobs) == 0 {
		return nil
	}
	title := fmt.Sprintf("Jobs that ran and will run again next year: %d", len(jobs))
	if err := tell(title, oneShotsText(jobs)); err != nil {
		return err
	}
	return rt.scheduler.Asked(jobs)
}

func oneShotsText(jobs []scheduler.ScheduledJob) string {
	var b strings.Builder
	b.WriteString("Each names one date. I cannot tell whether it was meant for once or for every year, so all of them go on until you say.\n")
	for i, j := range jobs {
		if i == oneShotsShown {
			fmt.Fprintf(&b, "And %d more: karmax status lists them.\n", len(jobs)-i)
			break
		}
		what := payloadText(j.Payload)
		if task, _ := j.Payload["task"].(string); task != "" {
			what = task
		}
		next := ""
		if j.NextRun != nil {
			next = ", next " + j.NextRun.Local().Format("2 Jan 2006 15:04")
		}
		fmt.Fprintf(&b, "- %s: %s%s. Id %s\n", parkedLine(j.Name), parkedLine(what), next, j.ID)
	}
	b.WriteString("To keep one every year: karmax scheduler yearly <id>\nTo end one that was meant for once: karmax scheduler retire <id>")
	return b.String()
}
