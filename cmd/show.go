package cmd

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/waygatetech/tix/internal/tix"
)

// formatLines renders an optional line count, "unknown" when it was never
// estimated or measured.
func formatLines(n *int) string {
	if n == nil {
		return "unknown"
	}
	return fmt.Sprint(*n)
}

// formatTimestamp renders a stored time the way the database holds it: UTC, to
// the second. A ticket's timestamps are compared across machines often enough
// that a local-time rendering would be the wrong default.
func formatTimestamp(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

var showEvents bool

var showCmd = &cobra.Command{
	Use:               "show [id]",
	Short:             "Show a ticket",
	Args:              cobra.ExactArgs(1),
	PersistentPreRunE: initDB,
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := tix.ResolveRef(args[0])
		if err != nil {
			return err
		}

		ticket, err := tix.Show(id)
		if err != nil {
			return err
		}
		if err := requireProjectMatch(ticket, project); err != nil {
			return err
		}
		if showEvents {
			events, err := tix.Events(id)
			if err != nil {
				return err
			}
			if jsonOutput {
				return printJSON(events, compactOutput, fieldsOutput)
			}
			for _, e := range events {
				fmt.Printf("%s %s %s\n", formatTimestamp(e.At), e.Event, e.Data)
			}
			return nil
		}
		if jsonOutput {
			return printJSON(ticket, compactOutput, fieldsOutput)
		}

		prefix, err := tix.PrefixFor(ticket.Project)
		if err != nil {
			return err
		}
		shorts, err := tix.ShortIDMap()
		if err != nil {
			return err
		}
		fmt.Printf("%s [P%d] %s (%s, %s)\n",
			tix.FormatID(prefix, ticket.ID, shorts), ticket.Priority, ticket.Title, ticket.Status, ticket.Project)
		// Timestamps print here and nowhere else in the plain output: a listing
		// is read a screen at a time, and this is the view with room for them.
		fmt.Printf("created %s, updated %s (idle %s)\n",
			formatTimestamp(ticket.CreatedAt), formatTimestamp(ticket.UpdatedAt),
			tix.FormatAge(time.Since(ticket.UpdatedAt)))
		if ticket.ParentID != nil {
			parent, err := tix.Show(*ticket.ParentID)
			if err != nil {
				return err
			}
			fmt.Printf("parent: %s %s\n", tix.FormatID(prefix, parent.ID, shorts), parent.Title)
		}
		if ticket.SplitFromID != nil {
			origin, err := tix.Show(*ticket.SplitFromID)
			if err != nil {
				return err
			}
			fmt.Printf("split from: %s %s\n", tix.FormatID(prefix, origin.ID, shorts), origin.Title)
		}
		if ticket.EstimatedLines != nil || ticket.ActualLines != nil {
			fmt.Printf("lines: estimated %s, actual %s\n", formatLines(ticket.EstimatedLines), formatLines(ticket.ActualLines))
		}
		if len(ticket.DependsOnIDs) > 0 {
			fmt.Println("depends on:")
			for _, depID := range ticket.DependsOnIDs {
				dep, err := tix.Show(depID)
				if err != nil {
					return err
				}
				marker := ""
				if dep.Status == "done" {
					marker = "x "
				}
				fmt.Printf("  %s%s [P%d] %s\n", marker, tix.FormatID(prefix, dep.ID, shorts), dep.Priority, dep.Title)
			}
		}
		if plan := ticket.Plan; plan != nil {
			fmt.Printf("plan: %s\n", plan.Path)
			printPlanList("concepts", plan.Concepts)
			printPlanList("new concepts", plan.NewConcepts)
			printPlanList("paths", plan.Paths)
			printPlanList("contracts changed", plan.ContractsChanged)
			printPlanList("acceptance", plan.Acceptance)
			for _, d := range plan.Decisions {
				fmt.Printf("  decision: %s (recommend %s)\n", d.Q, d.Recommend)
			}
		}
		if ticket.Body != "" {
			fmt.Println(ticket.Body)
		}
		notes, err := tix.Notes(id)
		if err != nil {
			return err
		}
		if len(notes) > 0 {
			fmt.Println("notes:")
			for _, n := range notes {
				body := strings.ReplaceAll(strings.TrimSpace(n.Body), "\n", "\n    ")
				fmt.Printf("  %s %s\n", formatTimestamp(n.At), body)
			}
		}

		children, err := tix.ListTickets(tix.ListOptions{Project: ticket.Project, ShowAll: true, ParentID: &ticket.ID})
		if err != nil {
			return err
		}
		if len(children) > 0 {
			fmt.Println("children:")
			for _, child := range children {
				marker := ""
				if child.Status == "done" {
					marker = "x "
				}
				fmt.Printf("  %s%s [P%d] %s\n", marker, tix.FormatID(prefix, child.ID, shorts), child.Priority, child.Title)
			}
		}
		return nil
	},
}

// printPlanList prints one plan field on a line, skipping it when empty.
func printPlanList(label string, items []string) {
	if len(items) > 0 {
		fmt.Printf("  %s: %s\n", label, strings.Join(items, ", "))
	}
}

func init() {
	showCmd.Flags().StringVarP(&project, "project", "p", "", "project the ticket must belong to (errors on mismatch)")
	showCmd.Flags().BoolVar(&jsonOutput, "json", false, "output ticket as JSON")
	showCmd.Flags().BoolVar(&compactOutput, "compact", false, "minify JSON output")
	showCmd.Flags().BoolVar(&showEvents, "events", false, "print the ticket's lifecycle event timeline")
	showCmd.Flags().StringVar(&fieldsOutput, "fields", "", "comma-separated JSON fields to include")
	rootCmd.AddCommand(showCmd)
}
