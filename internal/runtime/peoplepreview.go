package runtime

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

const previewDays = 30

// PreviewPeople writes what KARMAX_PEOPLE=on would change today. It only
// reads: s may be open for reading alone, and nothing is sent.
func PreviewPeople(w io.Writer, s *store.Store, cfg *config.KarmaxConfig, loops []loopkit.Loop, getenv func(string) string, now time.Time) error {
	fmt.Fprintln(w, "What KARMAX_PEOPLE=on would change today. Nothing is changed or sent by this.")

	fmt.Fprintln(w, "\nLogin of the separate sessions:")
	if strings.TrimSpace(getenv(circleLoginEnv)) == "" {
		fmt.Fprintf(w, "  MISSING. %s\n", noLoginText)
	} else {
		fmt.Fprintln(w, "  set")
	}

	chats, err := s.ChatsSince(now.AddDate(0, 0, -previewDays))
	if err != nil {
		return err
	}
	own := previewOperatorChats(cfg, getenv)
	fmt.Fprintf(w, "\nChats of the last %d days (%d):\n", previewDays, len(chats))
	for _, c := range chats {
		fmt.Fprintf(w, "  %s %s: %s\n", c.ChannelType, c.ChannelID, previewCircle(c.ChannelType, c.ChannelID, own))
	}
	fmt.Fprintln(w, "  Who writes decides as well: in a direct chat only your own proven account counts as you.")

	parked, err := ParkedIn(s)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "\nReminders, jobs and tasks that do not say who set them (%d). They stay, do not run, and you are asked once:\n", len(parked))
	for _, p := range parked {
		fmt.Fprintln(w, "  "+p.Title)
	}

	fmt.Fprintln(w, "\nLoops that a message or a webhook starts. Such a run is for whoever caused it, without your tools and memory:")
	none := true
	for _, l := range loops {
		if l.Webhook != "" {
			none = false
			fmt.Fprintf(w, "  %s: webhook %s has no signature, so its runs can use no model\n", l.Name, l.Webhook)
		}
		if len(l.Events) > 0 {
			none = false
			fmt.Fprintf(w, "  %s: on %s\n", l.Name, strings.Join(l.Events, ", "))
		}
	}
	if none {
		fmt.Fprintln(w, "  none")
	}
	fmt.Fprintln(w, "  Not looked at: loops installed as signed modules, and recipes. Loops on a schedule stay yours.")

	fmt.Fprintln(w, "\nWebhooks without a checked signature or secret. They are received, but no agent answers them:")
	none = true
	for _, r := range cfg.Webhooks.Routes {
		if r.Secret == "" || r.SignatureHeader == "" {
			none = false
			fmt.Fprintln(w, "  "+r.Path)
		}
	}
	ends, err := s.ListWebhookEndpoints()
	if err != nil {
		return err
	}
	for _, e := range ends {
		if e.Enabled && e.Secret == "" {
			none = false
			fmt.Fprintf(w, "  %s (%s)\n", e.Slug, e.Name)
		}
	}
	if none {
		fmt.Fprintln(w, "  none")
	}
	return nil
}

func previewOperatorChats(cfg *config.KarmaxConfig, getenv func(string) string) []operatorChannel {
	whatsApp := splitCSV(getenv("WHATSAPP_OPERATOR_CHATS"))
	if t := strings.TrimSpace(getenv("WHATSAPP_TARGET")); len(whatsApp) == 0 && t != "" {
		whatsApp = []string{t}
	}
	return operatorChatsByChannel(cfg.Comms.Channels, whatsApp)
}

func previewCircle(kind, chat string, own []operatorChannel) string {
	key := comms.ChatKey(kind, chat)
	listed := slices.ContainsFunc(own, func(ch operatorChannel) bool {
		return ch.kind == strings.ToLower(kind) && slices.ContainsFunc(ch.chats, func(c string) bool { return comms.ChatKey(kind, c) == key })
	})
	switch private := comms.PrivateChat(kind, chat); {
	case listed && private:
		return "yours, as now"
	case listed:
		return "CHANGES: listed as yours, but not known to be private; if it is a group it is answered as one, also when you write there"
	case private:
		return "one person's, in a session of its own (yours if the account is yours)"
	}
	return "a group's, in a session of its own (one person's if the channel says it is direct)"
}
