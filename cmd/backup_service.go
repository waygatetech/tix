package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/waygatetech/tix/internal/tix"
)

const (
	// backupServiceLabel is the launchd label, and so also the plist's name.
	backupServiceLabel = "tech.waygate.tix.backup"
	// backupStaleAfter is one day plus room for a run that starts late.
	backupStaleAfter = 26 * time.Hour
	// backupSchedule runs the job daily at noon, when a machine is likely to be
	// on (launchd makes up a run missed during sleep), and at every load, which
	// covers one missed while it was off.
	backupSchedule = "\t<key>RunAtLoad</key>\n\t<true/>\n" +
		"\t<key>StartCalendarInterval</key>\n\t<dict>\n" +
		"\t\t<key>Hour</key>\n\t\t<integer>12</integer>\n" +
		"\t\t<key>Minute</key>\n\t\t<integer>0</integer>\n" +
		"\t</dict>\n"
)

// backupRecord is what the scheduled job leaves behind for status to read. A
// failed run keeps the last snapshot that was written.
type backupRecord struct {
	Database   string    `json:"database"`
	RanAt      time.Time `json:"ran_at"`
	Error      string    `json:"error,omitempty"`
	Snapshot   string    `json:"snapshot,omitempty"`
	SnapshotAt time.Time `json:"snapshot_at,omitzero"`
}

// tixHomeFile is a file in ~/.tix, where the job keeps its log and record.
func tixHomeFile(name string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding home directory: %w", err)
	}
	return filepath.Join(home, ".tix", name), nil
}

// readBackupRecord returns a zero record when no run has been recorded.
func readBackupRecord(path string) (backupRecord, error) {
	var record backupRecord
	contents, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return record, nil
	}
	if err != nil {
		return record, fmt.Errorf("reading backup record: %w", err)
	}
	if err := json.Unmarshal(contents, &record); err != nil {
		return backupRecord{}, fmt.Errorf("decoding %s: %w", path, err)
	}
	return record, nil
}

// writeBackupRecord replaces the record in one rename, so status never reads a
// half-written one.
func writeBackupRecord(path string, record backupRecord) (err error) {
	contents, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encoding backup record: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Dir(path), err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".backup-status-*.tmp")
	if err != nil {
		return fmt.Errorf("creating backup record: %w", err)
	}
	defer func() {
		// After a successful rename there is nothing left to remove.
		if removeErr := os.Remove(tmp.Name()); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("removing unfinished backup record: %w", removeErr))
		}
	}()
	_, writeErr := tmp.Write(contents)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return fmt.Errorf("writing backup record: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("saving backup record: %w", err)
	}
	return nil
}

func takeScheduledSnapshot(ctx context.Context) (tix.BackupResult, error) {
	// Opening a missing database would create an empty one and back that up.
	if _, err := os.Stat(tix.DBPath()); err != nil {
		return tix.BackupResult{}, fmt.Errorf("finding database: %w", err)
	}
	if err := tix.InitDB(); err != nil {
		return tix.BackupResult{}, fmt.Errorf("opening database: %w", err)
	}
	defer tix.CloseDB()
	return tix.Backup(ctx, defaultKeepDays*24*time.Hour)
}

// runScheduledBackup is what the agent runs. Everything it writes to stderr, and
// the error it returns, ends up in the log.
func runScheduledBackup(ctx context.Context, stderr io.Writer, recordPath string) error {
	record, err := readBackupRecord(recordPath)
	if err != nil {
		// This run replaces the damaged record, so say what was wrong with it.
		fmt.Fprintf(stderr, "starting a new backup record: %v\n", err)
	}

	result, backupErr := takeScheduledSnapshot(ctx)
	record.Database = tix.DBPath()
	record.RanAt = time.Now().UTC()
	record.Error = ""
	if backupErr != nil {
		backupErr = fmt.Errorf("scheduled backup at %s: %w", record.RanAt.Format(time.RFC3339), backupErr)
		record.Error = backupErr.Error()
	}
	// A path means the snapshot verified, even if pruning then failed.
	if result.Path != "" {
		record.Snapshot = result.Path
		record.SnapshotAt = record.RanAt
	}
	return errors.Join(backupErr, writeBackupRecord(recordPath, record))
}

// backupProblems lists why scheduled backups cannot be relied on; none means
// healthy.
func backupProblems(installed, loaded bool, record backupRecord, now time.Time) []string {
	var problems []string
	switch {
	case !installed:
		problems = append(problems, "the job is not installed (run `tix backup install`)")
	case !loaded:
		problems = append(problems, "the job is not loaded (run `tix backup install`)")
	}
	if record.Error != "" {
		problems = append(problems, "the last run failed")
	}
	if record.Snapshot == "" {
		return append(problems, "no snapshot has been recorded")
	}
	if _, err := os.Stat(record.Snapshot); err != nil {
		problems = append(problems, fmt.Sprintf("the last snapshot cannot be read: %v", err))
	}
	if now.Sub(record.SnapshotAt) > backupStaleAfter {
		problems = append(problems, fmt.Sprintf("the last snapshot is older than %.0f hours", backupStaleAfter.Hours()))
	}
	return problems
}

func installBackupAgent(ctx context.Context, launchctl launchctlFunc, execPath string) (string, error) {
	plistPath, err := launchAgentPath(backupServiceLabel)
	if err != nil {
		return "", err
	}
	logPath, err := tixHomeFile("backup.log")
	if err != nil {
		return "", err
	}
	for _, dir := range []string{filepath.Dir(plistPath), filepath.Dir(logPath)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("creating %s: %w", dir, err)
		}
	}
	plist, err := launchAgentPlist(backupServiceLabel, []string{execPath, "backup", "run"}, backupSchedule, logPath)
	if err != nil {
		return "", fmt.Errorf("rendering plist: %w", err)
	}
	if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
		return "", fmt.Errorf("writing %s: %w", plistPath, err)
	}

	// The error is dropped on purpose: unloading fails when nothing was loaded,
	// which is the ordinary first install.
	_, _ = launchctl(ctx, "bootout", launchTarget(backupServiceLabel))
	if out, err := launchctl(ctx, "bootstrap", launchDomain(), plistPath); err != nil {
		return "", fmt.Errorf("launchctl bootstrap: %w: %s", err, strings.TrimSpace(out))
	}
	// bootstrap does not reliably run the job straight away. No -k: that would
	// kill a run RunAtLoad had already started, possibly mid-snapshot.
	if out, err := launchctl(ctx, "kickstart", launchTarget(backupServiceLabel)); err != nil {
		return "", fmt.Errorf("launchctl kickstart: %w: %s", err, strings.TrimSpace(out))
	}
	return plistPath, nil
}

// uninstallBackupAgent removes the job and nothing else: snapshots, the log and
// the record stay.
func uninstallBackupAgent(ctx context.Context, launchctl launchctlFunc) (string, error) {
	plistPath, err := launchAgentPath(backupServiceLabel)
	if err != nil {
		return "", err
	}
	// The error is dropped on purpose: the job may not be loaded.
	_, _ = launchctl(ctx, "bootout", launchTarget(backupServiceLabel))
	if err := os.Remove(plistPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("removing %s: %w", plistPath, err)
	}
	return plistPath, nil
}

func reportBackupStatus(ctx context.Context, launchctl launchctlFunc, stdout io.Writer, now time.Time) error {
	plistPath, err := launchAgentPath(backupServiceLabel)
	if err != nil {
		return err
	}
	recordPath, err := tixHomeFile("backup-status.json")
	if err != nil {
		return err
	}
	logPath, err := tixHomeFile("backup.log")
	if err != nil {
		return err
	}
	record, err := readBackupRecord(recordPath)
	if err != nil {
		return err
	}
	_, statErr := os.Stat(plistPath)
	installed := statErr == nil
	_, loadErr := launchctl(ctx, "print", launchTarget(backupServiceLabel))
	loaded := loadErr == nil

	fmt.Fprintf(stdout, "agent:         %s\n", yesNo(installed, plistPath, "not installed"))
	fmt.Fprintf(stdout, "loaded:        %s\n", yesNo(loaded, "yes", "no"))
	if record.Database != "" {
		fmt.Fprintf(stdout, "database:      %s\n", record.Database)
	}
	switch {
	case record.RanAt.IsZero():
		fmt.Fprintln(stdout, "last run:      none")
	case record.Error != "":
		fmt.Fprintf(stdout, "last run:      %s failed: %s\n", record.RanAt.Format(time.RFC3339), record.Error)
	default:
		fmt.Fprintf(stdout, "last run:      %s succeeded\n", record.RanAt.Format(time.RFC3339))
	}
	if record.Snapshot == "" {
		fmt.Fprintln(stdout, "last snapshot: none")
	} else {
		// Only a snapshot that passed verification is ever recorded.
		fmt.Fprintf(stdout, "last snapshot: %s (verified) %s\n", record.SnapshotAt.Format(time.RFC3339), record.Snapshot)
	}
	fmt.Fprintf(stdout, "log:           %s\n", logPath)

	problems := backupProblems(installed, loaded, record, now)
	if len(problems) > 0 {
		return fmt.Errorf("backups are unhealthy: %s", strings.Join(problems, "; "))
	}
	fmt.Fprintln(stdout, "health:        healthy")
	return nil
}

func requireBackupAgentSupport() error {
	return requireDarwin("tix backup install", "schedule `tix backup` with whatever scheduler you already use")
}

var backupInstallCmd = &cobra.Command{
	Use:   "install",
	Short: "Take a snapshot every day with a launchd agent",
	Long: `Take a snapshot every day with a launchd agent.

The agent runs at 12:00 and at every login, and keeps routine snapshots for 14
days. It backs up ~/.tix/tix.db (or TIX_DB from its own environment, which your
shell's does not reach), never a repo-local database.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := requireBackupAgentSupport(); err != nil {
			return err
		}
		execPath, err := launchAgentExec()
		if err != nil {
			return fmt.Errorf("finding the tix binary: %w", err)
		}
		plistPath, err := installBackupAgent(cmd.Context(), launchctlRun, execPath)
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "installed %s\nrun `tix backup status` to check the first snapshot\n", plistPath)
		return nil
	},
}

var backupUninstallCmd = &cobra.Command{
	Use:   "uninstall",
	Short: "Remove the daily snapshot agent, keeping the snapshots",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := requireBackupAgentSupport(); err != nil {
			return err
		}
		plistPath, err := uninstallBackupAgent(cmd.Context(), launchctlRun)
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "removed %s\nsnapshots are kept in ~/.backups/tix\n", plistPath)
		return nil
	},
}

var backupStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Report whether daily snapshots are healthy; exits 1 when they are not",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := requireBackupAgentSupport(); err != nil {
			return err
		}
		return reportBackupStatus(cmd.Context(), launchctlRun, cmd.OutOrStdout(), time.Now())
	},
}

// backupRunCmd opens the database itself, so a failure to open it is recorded.
var backupRunCmd = &cobra.Command{
	Use:    "run",
	Short:  "Take the scheduled snapshot and record the outcome",
	Args:   cobra.NoArgs,
	Hidden: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		recordPath, err := tixHomeFile("backup-status.json")
		if err != nil {
			return err
		}
		return runScheduledBackup(cmd.Context(), cmd.ErrOrStderr(), recordPath)
	},
}

func init() {
	backupCmd.AddCommand(backupInstallCmd, backupUninstallCmd, backupStatusCmd, backupRunCmd)
}
