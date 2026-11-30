package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mdp/qrterminal/v3"
	"github.com/spf13/cobra"
)

func deviceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "device",
		Aliases: []string{"devices"},
		Short:   "Pair the phone app and manage paired phones",
		Long: "A phone pairs once and gets a token of its own. It reaches only the app's\n" +
			"routes (chat, approvals, notifications, memory reads, device actions, push,\n" +
			"location), never the tool or configuration routes directly.\n\n" +
			"But a phone that may chat (api.device.chat, on by default) talks to the agent\n" +
			"with YOUR authority, as your WhatsApp chat does, and the agent can use every\n" +
			"tool it has, shell included. It can also approve pending proposals that are not\n" +
			"on the hard floor. Treat a paired phone like a logged-in session: if it is lost,\n" +
			"run `karmax device revoke` at once. That refuses its token, stops its running\n" +
			"chats, cancels the tasks its requests became and drops its push tokens.\n" +
			"Set api.device.chat: false in karmax.yaml to pair phones for location,\n" +
			"notifications and approvals only.",
	}
	cmd.AddCommand(devicePairCmd(), deviceLsCmd(), deviceRevokeCmd(), devicePrimaryCmd(), devicePingCmd())
	return cmd
}

func devicePairCmd() *cobra.Command {
	var name string
	var minutes int
	var primary bool
	cmd := &cobra.Command{
		Use:   "pair",
		Short: "Print a one-time pairing code and QR code for the phone app",
		RunE: func(*cobra.Command, []string) error {
			out, err := apiPOSTJSON("/api/devices/pair", map[string]any{"name": name, "minutes": minutes, "primary": primary}, 0)
			if err != nil {
				return err
			}
			code, _ := out["code"].(string)
			link, _ := out["link"].(string)
			expires, _ := out["expires_at"].(string)
			urls := asStrList(out["urls"])

			fmt.Println("Scan this with the phone's camera (it opens KARMAX's pairing screen, which")
			fmt.Println("shows the addresses below and asks you to confirm), or in the app go to")
			fmt.Println("config → pair this phone and type the code.")
			if chat, _ := out["chat"].(bool); chat {
				fmt.Println("This phone will be able to chat: it acts with your authority through the agent.")
			} else {
				fmt.Println("Chat from phones is off (api.device.chat): location, notifications, approvals.")
			}
			fmt.Println()
			qrterminal.GenerateWithConfig(link, qrterminal.Config{
				Level: qrterminal.L, Writer: os.Stdout, HalfBlocks: true,
				BlackChar: qrterminal.BLACK_BLACK, WhiteChar: qrterminal.WHITE_WHITE,
				BlackWhiteChar: qrterminal.BLACK_WHITE, WhiteBlackChar: qrterminal.WHITE_BLACK,
				QuietZone: 2,
			})
			fmt.Printf("\n  code     %s   (typed: only over the tailnet, https or on this machine)\n", formatPairCode(code))
			if t, err := time.Parse(time.RFC3339, expires); err == nil {
				fmt.Printf("  expires  %s (in %s, single use)\n", t.Local().Format("15:04"), time.Until(t).Round(time.Minute))
			}
			fmt.Println("  reaches")
			for _, u := range urls {
				fmt.Printf("    %s\n", u)
			}
			fmt.Printf("\n  The QR code holds a one-time pairing secret: show it only to your phone.\n")
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "what to call this phone (default: the name the phone gives)")
	cmd.Flags().IntVar(&minutes, "minutes", 0, "how long the code lives, at most 60 (default: api.device.pair_code_minutes, 10)")
	cmd.Flags().BoolVar(&primary, "primary", false, "this is your own phone: its location is where you are (the first phone paired is, by default)")
	return cmd
}

// formatPairCode shows a code in groups of three, the way it is easiest to
// type; the server ignores the dashes.
func formatPairCode(code string) string {
	var parts []string
	for len(code) > 3 {
		parts = append(parts, code[:3])
		code = code[3:]
	}
	return strings.Join(append(parts, code), "-")
}

func deviceLsCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List paired phones",
		RunE: func(*cobra.Command, []string) error {
			out, err := apiGET("/api/devices")
			if err != nil {
				return err
			}
			devs := asList(out["devices"])
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tNAME\tPLATFORM\tPAIRED\tLAST SEEN\tSTATE")
			shown := 0
			for _, d := range devs {
				state := "active"
				if p, _ := d["primary"].(bool); p {
					state = "active, your phone"
				}
				if r, _ := d["revoked_at"].(string); r != "" {
					if !all {
						continue
					}
					state = "revoked " + shortTime(r)
				}
				id, _ := d["id"].(string)
				if len(id) > 8 {
					id = id[:8]
				}
				seen, _ := d["last_seen_at"].(string)
				created, _ := d["created_at"].(string)
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", id, d["name"], d["platform"], shortTime(created), shortTime(seen), state)
				shown++
			}
			if err := w.Flush(); err != nil {
				return err
			}
			if shown == 0 {
				fmt.Println("No paired phones. Pair one with `karmax device pair`.")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "include revoked phones")
	return cmd
}

func shortTime(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return "—"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func deviceRevokeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <id>",
		Short: "Refuse a phone's token from now on (the id or its first characters, from `ls`)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			out, err := apiDo(http.MethodDelete, "/api/devices/"+url.PathEscape(args[0]), nil, 0)
			if err != nil {
				return err
			}
			d, _ := out["revoked"].(map[string]any)
			fmt.Printf("Revoked %v (%v): its token is refused and it gets no pushes.\n", d["name"], d["id"])
			fmt.Printf("  chats stopped    %v\n", out["chats_stopped"])
			fmt.Printf("  tasks cancelled  %d\n", len(asStrList(out["tasks_cancelled"])))
			if e, _ := out["tasks_error"].(string); e != "" {
				fmt.Printf("  could not cancel its tasks: %s — check `karmax task list`\n", e)
			}
			return nil
		},
	}
}

func devicePrimaryCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "primary <id>",
		Short: "Mark your own phone: its location is where you are",
		Long: "Only the primary phone's location (or a point posted with your own token)\n" +
			"moves \"where the operator is\". Other paired phones keep their own history.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			out, err := apiPOSTJSON("/api/devices/"+url.PathEscape(args[0])+"/primary", nil, 0)
			if err != nil {
				return err
			}
			d, _ := out["primary"].(map[string]any)
			fmt.Printf("%v (%v) is now your phone.\n", d["name"], d["id"])
			return nil
		},
	}
}

func devicePingCmd() *cobra.Command {
	var device, screen, message string
	cmd := &cobra.Command{
		Use:   "ping",
		Short: "Send a ping notification to the phone (opens a screen when tapped)",
		RunE: func(*cobra.Command, []string) error {
			path := "/api/device/ping"
			if device != "" {
				path += "?device=" + url.QueryEscape(device)
			}
			out, err := apiPOSTJSON(path, map[string]any{"screen": screen, "body": message}, 0)
			if err != nil {
				return err
			}
			fmt.Printf("Pinged %v device(s).\n", out["devices"])
			return nil
		},
	}
	cmd.Flags().StringVar(&device, "device", "", "full device id (default: every paired phone)")
	cmd.Flags().StringVar(&screen, "screen", "settings", "screen the tap opens: settings, inbox, chat or notifications")
	cmd.Flags().StringVar(&message, "message", "", "notification text")
	return cmd
}
