package runtime

import (
	"os"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

const (
	noLoginTitle = "KARMAX_PEOPLE is on, but " + circleLoginEnv + " is not set"
	noLoginText  = "Until it is set, messages from other people and groups are not answered by a session, and what is said " +
		"in chats and sessions is not read into memory by one. Nothing is lost: it is kept and read once the login is there. " +
		"To set it, run `claude setup-token` as yourself, give KARMAX the token in " + circleLoginEnv + ", and restart KARMAX."
	noLoginGroup = "circle-login"
	noLoginEvery = 24 * time.Hour
)

// tellNoLogin says at the start that the login of the confined sessions is
// missing: in the log each time, and to the operator once a day.
func (rt *KarmaxRuntime) tellNoLogin() {
	if !circle.Gated() || strings.TrimSpace(os.Getenv(circleLoginEnv)) != "" {
		return
	}
	rt.log.Error(noLoginTitle + ". " + noLoginText)
	if rt.store == nil {
		return
	}
	if _, told, err := rt.store.KVGet(noLoginGroup, "told"); err != nil || told {
		return
	}
	builtin.PushAppNotificationQuiet(rt.store, rt.loopDefaultAgent, "alert", noLoginTitle, noLoginText)
	if rt.reportOperator != nil {
		if err := rt.reportOperator(noLoginTitle + ". " + noLoginText); err != nil {
			rt.log.Warn("the operator was told only in the app that the login is missing", zap.Error(err))
			return // told again at the next start
		}
	}
	if err := rt.store.KVSet(noLoginGroup, "told", "1", noLoginEvery); err != nil {
		rt.log.Warn("could not keep that the operator was told of the missing login", zap.Error(err))
	}
}
