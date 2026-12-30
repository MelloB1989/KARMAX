package agent

import "context"

func reviewOrigin(a *Agent, ctx context.Context) string { return a.delegationOrigin(ctx).RequestID }
