package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/MelloB1989/karmax/internal/memsuggest"
)

const suggestionsPath = "/api/memory/suggestions"

func memorySuggestionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "suggestions", Short: "List the notes that everybody of a boundary could be told, to say yes or no to", Args: cobra.NoArgs, SilenceUsage: true,
		Long: "List what KARMAX_MEMORY_ROUTING=suggest found that everybody of a boundary could be told. Nothing is shared until you say yes; a no is remembered and not asked again. A number keeps its meaning, and a note that changed after it was listed is refused.",
		RunE: func(c *cobra.Command, _ []string) error {
			res, err := apiPOSTJSON(suggestionsPath, map[string]any{"do": "list"}, 10*time.Minute)
			if err != nil {
				return err
			}
			b, err := json.Marshal(res["result"])
			if err != nil {
				return err
			}
			var all []memsuggest.Suggestion
			if err := json.Unmarshal(b, &all); err != nil {
				return err
			}
			printSuggestions(c.OutOrStdout(), all)
			return nil
		},
	}
	cmd.AddCommand(suggestionAnswerCmd("yes", "Tell everybody of its boundary what a suggested note says"),
		suggestionAnswerCmd("no", "Keep a suggested note to yourself, and never be asked about it again"))
	return cmd
}

func printSuggestions(w io.Writer, all []memsuggest.Suggestion) {
	if len(all) == 0 {
		fmt.Fprintln(w, "nothing is suggested")
		return
	}
	for _, s := range all {
		date := ""
		if !s.Date.IsZero() {
			date = ", " + s.Date.Format(time.DateOnly)
		}
		fmt.Fprintf(w, "%d. %s\n   for:    everybody at %s\n   from:   %s%s\n   reason: %s\n", s.Number, visible(s.Text), visible(s.Boundary), visible(s.From), date, visible(s.Reason))
	}
	fmt.Fprintln(w, "\nkarmax memory suggestions yes <number>... | no <number>...")
}

// visible is a text with every character that a terminal would act on, or not
// show, written out: whoever says yes has to see all of it.
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
			continue
		}
		b.WriteString(strings.Trim(strconv.QuoteRuneToASCII(r), "'"))
	}
	return b.String()
}

func suggestionAnswerCmd(do, short string) *cobra.Command {
	return &cobra.Command{Use: do + " <number>...", Short: short, Args: cobra.MinimumNArgs(1), SilenceUsage: true,
		RunE: func(c *cobra.Command, args []string) error {
			numbers := make([]int, len(args))
			for i, a := range args {
				n, err := strconv.Atoi(a)
				if err != nil || n < 1 {
					return fmt.Errorf("%q is not the number of a suggestion", a)
				}
				numbers[i] = n
			}
			failed := 0
			for _, n := range numbers {
				res, err := apiPOSTJSON(suggestionsPath, map[string]any{"do": do, "number": n, "by": openBy()}, 10*time.Minute)
				switch list, _ := res["list"].(string); {
				case err != nil:
					failed++
					fmt.Fprintf(c.ErrOrStderr(), "%d: %s\n", n, visible(err.Error()))
				case list != "":
					fmt.Fprintf(c.OutOrStdout(), "%d is shared. Take it back with: karmax memory close --boundary <name> --list %s\n", n, list)
				default:
					fmt.Fprintf(c.OutOrStdout(), "%d stays as it is and is not asked again\n", n)
				}
			}
			if failed > 0 {
				return fmt.Errorf("%d of %d were not answered", failed, len(numbers))
			}
			return nil
		}}
}
