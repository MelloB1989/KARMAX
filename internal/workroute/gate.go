package workroute

import (
	"context"
	"errors"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// consult asks once, if the gate every paid call passes lets it: limit is how
// many calls routing may have made today for this one still to be made. A
// non-empty reason is why there is no answer.
func (r *Router) consult(ctx context.Context, st askState, qs loopkit.Questions, n int, limit int64) (answer, string) {
	return r.consulted(ctx, limit, func(ctx context.Context) (answer, error) { return r.ask(ctx, st, qs, n) })
}

func (r *Router) consulted(ctx context.Context, limit int64, ask func(context.Context) (answer, error)) (answer, string) {
	if r.o.Decide == nil {
		return answer{}, ReasonNoAnswer
	}
	a, err := ask(jevgate.For(ctx, jevgate.Routing, limit))
	switch {
	case err == nil:
		return a, ""
	case ctx.Err() != nil:
		return answer{}, ReasonNoAnswer
	case errors.Is(err, jevgate.ErrLimit):
		return answer{}, ReasonLimit
	case errors.Is(err, errUnusable), errors.Is(err, jev.ErrInvalidRequest), errors.Is(err, jev.ErrInvalidQuestion):
		r.log.Warn("work: the model could not answer the question", zap.Error(err))
		return answer{}, ReasonUnusable
	}
	r.log.Debug("work: no answer from the decision model", zap.Error(err))
	return answer{}, ReasonNoAnswer
}
