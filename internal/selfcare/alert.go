package selfcare

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// alert is one thing the operator was told, for however many faults it causes.
// They are told once that it began and once that it is over.
type alert struct {
	ID    string `json:"id"`
	Cause string `json:"cause"`
	Title string `json:"title"`
	// Paying: whatever else asks to be paid about now asks for the same.
	Paying bool     `json:"paying,omitempty"`
	Faults []string `json:"faults"`
	Made   int64    `json:"made"`
	Told   int64    `json:"told,omitempty"`
	Over   int64    `json:"over,omitempty"`
}

// samePayment is how near two demands for payment have to be to be one. A loop
// repeats, in words of its own, what the service it calls answered.
const samePayment = time.Hour

// cause is what faults of one origin have in common: the service that fails,
// or else the message.
func (f *fault) cause() string {
	if f.Kind == KindCall {
		return "service:" + f.Path
	}
	return f.Template
}

func (f *fault) critical() bool {
	return f.Verdict != nil && f.Verdict.Real >= operatorsAbove && f.Verdict.Urgency >= 2.5
}

func (c *Checker) saveAlert(a *alert, faults ...*fault) error {
	row, err := rowOf("alert", a.ID, a.Made, a)
	if err != nil {
		return err
	}
	rows := append(faultRows(faults), row)
	return c.o.Store.SaveSelfcare(rows...)
}

// alert tells the operator of the faults that need them.
func (r *round) alert(ctx context.Context, faults []*fault) error {
	if len(faults) == 0 {
		return nil
	}
	var err error
	if r.alerts, err = loadRows[alert](r.c.o.Store, "alert"); err != nil {
		return err
	}
	// Services first: they are the cause, and the rest join them.
	sort.SliceStable(faults, func(i, j int) bool { return faults[i].Kind == KindCall && faults[j].Kind != KindCall })
	for _, f := range faults {
		if f.Alert != "" {
			continue
		}
		a := r.alertFor(f)
		if a == nil {
			a = &alert{ID: digest(fmt.Sprint(f.cause(), r.now.UnixNano()))[:16], Cause: f.cause(), Title: f.title(), Paying: f.Paying, Made: r.now.UnixMilli()}
			r.alerts = append(r.alerts, a)
		}
		a.Faults, f.Alert = append(a.Faults, f.ID), a.ID
		if err := r.c.saveAlert(a, f); err != nil {
			return err
		}
	}
	for _, a := range r.alerts {
		if a.Told != 0 || a.Over != 0 {
			continue
		}
		err := errors.New("there is no way to reach the operator")
		if n := r.notice(a); n.Title != "" && r.c.o.Tell != nil {
			err = r.c.o.Tell(ctx, n)
		}
		if err != nil {
			r.late("the operator could not be told of a fault; trying again at the next check", err)
			continue
		}
		a.Told = r.now.UnixMilli()
		if err := r.c.saveAlert(a); err != nil {
			return err
		}
	}
	return nil
}

func (r *round) late(what string, err error) {
	if errors.Is(err, ErrLater) {
		r.c.o.Log.Debug(what, zap.Error(err))
		return
	}
	r.c.o.Log.Warn(what, zap.Error(err))
}

// alertFor finds the alert, not over yet, that a fault belongs to.
func (r *round) alertFor(f *fault) *alert {
	for _, a := range r.alerts {
		if a.Over != 0 {
			continue
		}
		if a.Cause == f.cause() {
			return a
		}
		if !a.Paying || !f.Paying || f.Kind == KindCall {
			continue
		}
		for _, id := range a.Faults {
			if m := r.byID[id]; m != nil && max(m.Last-f.Last, f.Last-m.Last) <= samePayment.Milliseconds() {
				return a
			}
		}
	}
	return nil
}

func (r *round) notice(a *alert) Notice {
	n := Notice{}
	var first *fault
	var others []string
	for _, id := range a.Faults {
		f := r.byID[id]
		if f == nil || f.Closed != 0 {
			continue
		}
		n.Critical = n.Critical || f.critical()
		if first == nil {
			first = f
		} else {
			others = append(others, f.Path)
		}
	}
	if first == nil {
		return n
	}
	_, why := first.forOperator()
	// The title names the fault: the app shows one alert per title for hours.
	n.Title = "KARMAX needs you: " + first.title()
	n.Text = fmt.Sprintf("%s\nSince %s, seen %d times. Item %s.", why, time.UnixMilli(first.First).Format("2 Jan 15:04"), first.Count, first.Item)
	if len(others) > 0 {
		n.Text += fmt.Sprintf("\nThe same cause stops %d more: %s.", len(others), listed(others))
	}
	n.Text += "\nTell KARMAX to dismiss it if you want to hear no more of it."
	return n
}

func listed(names []string) string {
	const most = 5
	if len(names) > most {
		return strings.Join(names[:most], ", ") + " and others"
	}
	return strings.Join(names, ", ")
}

// allClear ends the alerts whose every fault is closed, and says so once.
func (r *round) allClear(ctx context.Context) error {
	var err error
	if r.alerts, err = loadRows[alert](r.c.o.Store, "alert"); err != nil {
		return err
	}
	for _, a := range r.alerts {
		if a.Over != 0 {
			continue
		}
		var closed []*fault
		open, dismissed := false, true
		for _, id := range a.Faults {
			if f := r.byID[id]; f != nil {
				open = open || f.Closed == 0
				dismissed = dismissed && f.Dismissed != 0
				closed = append(closed, f)
			}
		}
		if open {
			continue
		}
		// Nothing to say of what was never told, or of what they dismissed.
		if a.Told != 0 && !dismissed && r.c.o.Tell != nil {
			text := "It has stayed away for a day and works again."
			if n := len(a.Faults); n > 1 {
				text = fmt.Sprintf("All %d faults it caused have stayed away for a day.", n)
			}
			if err := r.c.o.Tell(ctx, Notice{Title: "KARMAX: over: " + a.Title, Text: text, Over: true}); err != nil {
				r.late("the operator could not be told that a fault is over; trying again at the next check", err)
				continue
			}
		}
		a.Over = r.now.UnixMilli()
		for _, f := range closed {
			f.Alert = ""
		}
		if err := r.c.saveAlert(a, closed...); err != nil {
			return err
		}
	}
	return nil
}

// Dismiss closes a fault for good, because the operator said so. It opens
// again only when it comes back after weeks without it. Whoever calls this
// has made sure that it is the operator who asks.
func (c *Checker) Dismiss(ctx context.Context, item, why string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	faults, err := loadRows[fault](c.o.Store, "fault")
	if err != nil {
		return err
	}
	var its []*fault
	for _, f := range faults {
		if f.Item == item && f.Closed == 0 {
			f.Dismissed = c.o.Now().UnixMilli()
			f.Closing = f.Dismissed
			its = append(its, f)
		}
	}
	if len(its) == 0 {
		return fmt.Errorf("selfcare: %s is not an open fault", item)
	}
	if err := c.save(its...); err != nil {
		return err
	}
	if strings.TrimSpace(why) == "" {
		why = "Dismissed by the operator."
	}
	if _, err := c.o.Work.Drop(ctx, item, work.Actor{Kind: work.Operator, Reason: "dismissed"}, why); err != nil {
		for _, f := range its {
			f.Dismissed, f.Closing = 0, 0
		}
		return errors.Join(err, c.save(its...))
	}
	for _, f := range its {
		f.Closed, f.Closing = f.Closing, 0
	}
	return c.save(its...)
}

// forget drops what no check will look at again.
func (r *round) forget() error {
	old := r.now.Add(-forget).UnixMilli()
	var faults, changes, alerts []string
	for _, f := range r.faults {
		if (f.Closed != 0 || f.Item == "") && max(f.Last, f.Closed) < old {
			faults = append(faults, f.ID)
		}
	}
	for _, ch := range r.changes {
		if ch.At < old {
			changes = append(changes, ch.ID)
		}
	}
	for _, a := range r.alerts {
		if a.Over != 0 && a.Over < old || a.Told == 0 && a.Made < old {
			alerts = append(alerts, a.ID)
		}
	}
	st := r.c.o.Store
	return errors.Join(st.DeleteSelfcare("fault", faults...), st.DeleteSelfcare("change", changes...), st.DeleteSelfcare("alert", alerts...))
}
