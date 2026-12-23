package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/waygatetech/tix/internal/tix"
)

var closeNoChange bool

var closeCmd = &cobra.Command{
	Use:   "close ID --no-change",
	Short: "Close a ticket that changed nothing",
	Long: `Close a ticket that needed no code change, such as a decision.

It refuses unless there are no commits and no uncommitted or untracked files of
the ticket's since it was claimed. No hook runs. A ticket with changes closes
with tix done.`,
	Args:              cobra.ExactArgs(1),
	PersistentPreRunE: initDB,
	RunE: func(cmd *cobra.Command, args []string) error {
		if !closeNoChange {
			return fmt.Errorf("close needs --no-change; for a ticket with changes run tix done %s", args[0])
		}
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
		// A working directory tix cannot name just means no worktree override.
		cwd, _ := os.Getwd()
		if err := tix.CloseNoChange(cmd.Context(), id, cwd); err != nil {
			return fmt.Errorf("close failed: %w", err)
		}
		prefix, err := tix.PrefixFor(ticket.Project)
		if err != nil {
			return err
		}
		shorts, err := tix.ShortIDMap()
		if err != nil {
			return err
		}
		fmt.Printf("%s done %s\n", tix.FormatID(prefix, id, shorts), ticketContext(ticket))
		return nil
	},
}

func init() {
	closeCmd.Flags().BoolVar(&closeNoChange, "no-change", false, "verify nothing changed since claim, then close")
	closeCmd.Flags().StringVarP(&project, "project", "p", "", "project the ticket must belong to (errors on mismatch)")
	rootCmd.AddCommand(closeCmd)
}
