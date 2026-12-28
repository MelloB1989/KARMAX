package runtime

import (
	"context"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/identity"
	sourcegh "github.com/MelloB1989/karmax/internal/sources/github"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// OperatorsOwn is every name and login the configuration gives the operator,
// and the ids that are theirs by it or were learned as theirs. Who has the role
// in the directory of people is not in it.
func OperatorsOwn(cfg *config.KarmaxConfig, s *store.Store) (names []string, handles []store.PersonHandle, err error) {
	whatsApp := splitCSV(os.Getenv("WHATSAPP_OPERATOR_CHATS"))
	if len(whatsApp) == 0 { // the runtime falls back to where it sends
		whatsApp = splitCSV(os.Getenv("WHATSAPP_TARGET"))
		for _, ch := range cfg.Comms.Channels {
			if strings.EqualFold(strings.TrimSpace(ch.Type), "whatsapp") {
				whatsApp = append(whatsApp, splitCSV(ch.Settings["target_chat"])...)
			}
		}
	}
	add := func(channel, id string) {
		if h, err := identity.NewHandle(channel, "", id); err == nil { // a group is nobody
			handles = append(handles, h)
		}
	}
	for i, c := range whatsApp {
		whatsApp[i] = comms.PlainNumber(c)
		add("whatsapp", whatsApp[i])
	}
	names = operatorNames(whatsApp)
	if mail := os.Getenv("KARMAX_GOOGLE_ACCOUNT"); strings.Contains(mail, "@") {
		add("email", mail)
	}
	for _, k := range []string{"KARMAX_GITHUB_SCOPE", "KARMAX_GITHUB_OWN_ONLY"} {
		for login := range sourcegh.ParseScope(os.Getenv(k)) {
			if login != "*" {
				add("github", login)
			}
		}
	}
	for _, ch := range operatorChatsByChannel(cfg.Comms.Channels, nil) {
		for _, c := range ch.chats {
			names = append(names, c)
			add(ch.kind, c)
		}
	}
	learned, err := LearnedAliases(s)
	if err != nil {
		return nil, nil, err
	}
	for _, a := range learned {
		names = append(names, identity.Bare(a.ID))
		add("whatsapp", a.ID)
	}
	return slices.DeleteFunc(names, func(n string) bool { return strings.TrimSpace(n) == "" }), handles, nil
}

// LinkedWhatsApp is every id of the WhatsApp accounts KARMAX is linked to, the
// one it speaks through and those it only listens to, as their bridges tell:
// the number, and the "@lid". silent names the accounts whose bridge did not.
func LinkedWhatsApp(ctx context.Context) (ids, silent []string) {
	return linkedWhatsApp(ctx, hostpaths.WacliAPIURL(), os.Getenv)
}

func linkedWhatsApp(ctx context.Context, spoken string, getenv func(string) string) (ids, silent []string) {
	accounts := append([]listenAccount{{Name: "the one KARMAX speaks through", API: spoken}},
		listenAccounts(getenv, zap.NewNop())...)
	for _, a := range accounts {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		got, err := linkedAccount(cctx, a.API)
		cancel()
		if err != nil {
			silent = append(silent, a.Name)
			continue
		}
		ids = append(ids, got...)
		if !slices.ContainsFunc(got, func(id string) bool { return strings.HasSuffix(strings.ToLower(id), "@lid") }) {
			silent = append(silent, a.Name+" (its @lid)")
		}
	}
	return ids, silent
}
