package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/waygatetech/tix/internal/tix"
)

var (
	eventsSince string
	eventsKinds []string
)

var eventsCmd = &cobra.Command{
	Use:   "events",
	Short: "List ticket lifecycle events across tickets",
	Long: `List events such as reject and reopen across tickets, with the reason each
recorded, so repeated corrections can be read in one list.

--kind is repeatable and limits the list to those kinds. --since takes a window
like 30d, 4w, or 72h. The project defaults to the one registered for this
directory.`,
	PersistentPreRunE: initDB,
	RunE: func(cmd *cobra.Command, args []string) error {
		window, err := parseSince(eventsSince)
		if err != nil {
			return err
		}
		scope, err := projectScope()
		if err != nil {
			return err
		}
		rows, err := tix.ListEvents(tix.EventsQuery{
			Project: scope,
			Kinds:   eventsKinds,
			Since:   time.Now().UTC().Add(-window),
		})
		if err != nil {
			return fmt.Errorf("listing events: %w", err)
		}
		prefixes, err := tix.Prefixes()
		if err != nil {
			return err
		}
		shorts, err := tix.ShortIDMap()
		if err != nil {
			return err
		}
		for i := range rows {
			rows[i].Ticket = tix.FormatID(prefixes[rows[i].Project], rows[i].Ticket, shorts)
		}
		if jsonOutput {
			return printJSON(rows, compactOutput, fieldsOutput)
		}
		for _, r := range rows {
			fmt.Printf("%s  %s  %s  tier %s  %s\n", r.At.Format("2006-01-02 15:04"), r.Ticket, r.Kind, r.Tier, r.Reason)
		}
		return nil
	},
}

func init() {
	eventsCmd.Flags().StringVarP(&project, "project", "p", "", "project name (default: the project registered for this directory)")
	eventsCmd.Flags().StringArrayVar(&eventsKinds, "kind", nil, "only events of this kind, like reject or reopen (repeatable)")
	eventsCmd.Flags().StringVar(&eventsSince, "since", "30d", "window to list, like 30d, 4w, or 72h")
	eventsCmd.Flags().BoolVar(&jsonOutput, "json", false, "output events as JSON")
	eventsCmd.Flags().BoolVar(&compactOutput, "compact", false, "minify JSON output")
	eventsCmd.Flags().StringVar(&fieldsOutput, "fields", "", "comma-separated JSON fields to include")
	rootCmd.AddCommand(eventsCmd)
}
