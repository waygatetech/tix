package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/waygatetech/tix/internal/tix"
)

// maxKeepDays is a century. A time.Duration overflows a little under three
// centuries, which would put the cutoff in the future and prune everything.
const (
	maxKeepDays     = 36500
	defaultKeepDays = 14
)

var backupKeepDays int

var backupCmd = &cobra.Command{
	Use:   "backup",
	Short: "Write a verified snapshot of the database to ~/.backups/tix",
	Args:  cobra.NoArgs,
	// Not persistent: the agent subcommands must work without opening a database.
	PreRunE: initDB,
	RunE: func(cmd *cobra.Command, args []string) error {
		if backupKeepDays < 1 || backupKeepDays > maxKeepDays {
			return fmt.Errorf("--keep-days must be from 1 to %d, got %d", maxKeepDays, backupKeepDays)
		}
		result, err := tix.Backup(cmd.Context(), time.Duration(backupKeepDays)*24*time.Hour)
		if result.Path != "" {
			fmt.Printf("backed up %s to %s\n", tix.DBPath(), result.Path)
		}
		for _, path := range result.Pruned {
			fmt.Printf("pruned %s\n", path)
		}
		if err != nil {
			return fmt.Errorf("backing up: %w", err)
		}
		return nil
	},
}

func init() {
	backupCmd.Flags().IntVar(&backupKeepDays, "keep-days", defaultKeepDays, "days to keep routine snapshots; pre-migration ones are never removed")
	rootCmd.AddCommand(backupCmd)
}
