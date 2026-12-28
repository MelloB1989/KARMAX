package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/opsask"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
	"github.com/MelloB1989/karmax/internal/sources/googleacct"
	"github.com/MelloB1989/karmax/internal/tools"
)

// startPeopleAsks turns on messages to people in one-to-one Google Chats,
// written as opsask.people_account. Off while that is empty.
func (rt *KarmaxRuntime) startPeopleAsks(ctx context.Context) {
	account := strings.TrimSpace(rt.cfg.OpsAsk.PeopleAccount)
	if account == "" || rt.api == nil {
		return
	}
	if rt.google == nil {
		rt.publishCritical("", "messages to people are off: this host has no Google sources", nil)
		return
	}
	people := opsask.NewPeople(rt.store, directChat{c: rt.google.client, account: account, sent: rt.google.sent},
		opsask.PeopleConfig{CallbackHosts: rt.cfg.OpsAsk.AllowedCallbackHosts()}, rt.log.Named("people"))
	comms.KeepSends(rt.store)
	if rt.google.chat != nil {
		rt.google.chat.Claims(people.Claim) // before the loops start
	}
	go people.Run(ctx)
	rt.api.SetPeople(people)
}

// directChat is Google Chat as one account, for opsask.People.
type directChat struct {
	c       *googleacct.Client
	account string
	sent    tools.SentRecorder
}

func (d directChat) Find(ctx context.Context, email string) (string, string, error) {
	dm, err := d.c.Direct(ctx, d.account, email)
	if errors.Is(err, googleacct.ErrNoDirect) {
		err = fmt.Errorf("%w: %v", opsask.ErrNoChat, err)
	}
	return dm.Space, dm.User, err
}

func (d directChat) Post(ctx context.Context, space, thread, text, requestID string) (string, string, error) {
	m, err := d.c.SendOnce(ctx, d.account, space, thread, text, requestID)
	if err != nil {
		return "", "", err
	}
	// Written down as KARMAX's, so that memory never takes it for the
	// account holder's own words.
	d.sent.Record(tools.SentAs{Service: gchat.SourceName, Account: d.account, To: space, Text: text})
	return m.Thread, m.Name, nil
}

func (d directChat) Messages(ctx context.Context, space string, after time.Time, max int) ([]gchat.Message, error) {
	return d.c.DirectMessages(ctx, d.account, space, after, max)
}
