package cmd

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/waygatetech/tix/internal/tix"
	"golang.org/x/term"
)

// overrideHashFile is deliberately fixed: a flag or environment variable would
// let the caller choose which secret is accepted.
const overrideHashFile = tix.RootHashFile("/etc/tix/override.sha256")

var overrideReason string

var overrideCmd = &cobra.Command{
	Use:   "override ID --reason TEXT",
	Short: "Close a ticket without any gate, using the operator's secret",
	Long: `Close a ticket without any completion gate.

It asks for the override secret at a terminal, and records the reason and your OS
user. The secret's SHA-256 is read from /etc/tix/override.sha256, which root must
own and you must not be able to write.`,
	Args:              cobra.ExactArgs(1),
	PersistentPreRunE: initDB,
	RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(overrideReason) == "" {
			return errors.New("override needs --reason")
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
		stdin := int(os.Stdin.Fd())
		if !term.IsTerminal(stdin) {
			return errors.New("override reads the secret from a terminal; it cannot be piped in")
		}
		fmt.Fprint(cmd.ErrOrStderr(), "Override secret: ")
		secret, err := term.ReadPassword(stdin)
		fmt.Fprintln(cmd.ErrOrStderr())
		if err != nil {
			return fmt.Errorf("reading the override secret: %w", err)
		}
		if err := tix.Override(cmd.Context(), id, overrideReason, string(secret), overrideHashFile); err != nil {
			return fmt.Errorf("override failed: %w", err)
		}
		prefix, err := tix.PrefixFor(ticket.Project)
		if err != nil {
			return err
		}
		shorts, err := tix.ShortIDMap()
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s done (override) %s\n", tix.FormatID(prefix, id, shorts), ticketContext(ticket))
		return nil
	},
}

func init() {
	overrideCmd.Flags().StringVar(&overrideReason, "reason", "", "why the gates are being skipped (required)")
	overrideCmd.Flags().StringVarP(&project, "project", "p", "", "project the ticket must belong to (errors on mismatch)")
	rootCmd.AddCommand(overrideCmd)
}
