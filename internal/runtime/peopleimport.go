package runtime

import (
	"os"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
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
