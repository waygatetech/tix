package cmd

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/waygatetech/tix/internal/tix"
)

func fakeLaunchctl(calls *[]string) launchctlFunc {
	return func(_ context.Context, args ...string) (string, error) {
		*calls = append(*calls, args[0])
		return "", nil
	}
}

func TestInstallAndUninstallBackupAgent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	var calls []string

	plistPath, err := installBackupAgent(t.Context(), fakeLaunchctl(&calls), "/opt/a&b/tix")
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if want := filepath.Join(home, "Library", "LaunchAgents", backupServiceLabel+".plist"); plistPath != want {
		t.Fatalf("plist path = %s, want %s", plistPath, want)
	}
	plist, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatalf("reading plist: %v", err)
	}
	decoder := xml.NewDecoder(strings.NewReader(string(plist)))
	for {
		if _, err := decoder.Token(); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("plist is not well-formed: %v\n%s", err, plist)
		}
	}
	for _, want := range []string{
		"<string>/opt/a&amp;b/tix</string>\n\t\t<string>backup</string>\n\t\t<string>run</string>",
		"<key>RunAtLoad</key>",
		"<key>Hour</key>\n\t\t<integer>12</integer>",
		filepath.Join(home, ".tix", "backup.log"),
	} {
		if !strings.Contains(string(plist), want) {
			t.Errorf("plist is missing %q:\n%s", want, plist)
		}
	}
	if got := strings.Join(calls, " "); got != "bootout bootstrap kickstart" {
		t.Errorf("launchctl calls = %q", got)
	}

	snapshot := filepath.Join(home, ".backups", "tix", "snapshots", "kept.db")
	if err := os.MkdirAll(filepath.Dir(snapshot), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapshot, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := uninstallBackupAgent(t.Context(), fakeLaunchctl(&calls)); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if _, err := os.Stat(plistPath); !os.IsNotExist(err) {
		t.Errorf("plist still present: %v", err)
	}
	if _, err := os.Stat(snapshot); err != nil {
		t.Errorf("snapshot was not kept: %v", err)
	}
}

func TestRunScheduledBackupRecordsOutcome(t *testing.T) {
	home := t.TempDir()
	database := filepath.Join(home, "tix.db")
	t.Setenv("HOME", home)
	t.Setenv("TIX_DB", database)
	recordPath := filepath.Join(home, ".tix", "backup-status.json")

	if err := runScheduledBackup(t.Context(), io.Discard, recordPath); err == nil {
		t.Fatal("a missing database did not fail the run")
	}
	if _, err := os.Stat(database); !os.IsNotExist(err) {
		t.Fatalf("the failed run created a database: %v", err)
	}

	if err := tix.InitDB(); err != nil {
		t.Fatalf("creating database: %v", err)
	}
	tix.CloseDB()
	if err := runScheduledBackup(t.Context(), io.Discard, recordPath); err != nil {
		t.Fatalf("run: %v", err)
	}
	good, err := readBackupRecord(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	if good.Error != "" || good.Snapshot == "" || good.SnapshotAt.IsZero() {
		t.Fatalf("success record = %+v", good)
	}

	if err := os.WriteFile(database, []byte("not a database, just some text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runScheduledBackup(t.Context(), io.Discard, recordPath); err == nil {
		t.Fatal("a corrupt database did not fail the run")
	}
	failed, err := readBackupRecord(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	if failed.Error == "" || failed.Snapshot != good.Snapshot || !failed.SnapshotAt.Equal(good.SnapshotAt) {
		t.Fatalf("failure record = %+v, want an error and snapshot %s", failed, good.Snapshot)
	}
}

func TestBackupProblems(t *testing.T) {
	now := time.Now()
	snapshot := filepath.Join(t.TempDir(), "snapshot.db")
	if err := os.WriteFile(snapshot, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	good := backupRecord{Snapshot: snapshot, SnapshotAt: now.Add(-time.Hour)}
	failed := good
	failed.Error = "disk full"
	stale := good
	stale.SnapshotAt = now.Add(-27 * time.Hour)
	gone := good
	gone.Snapshot = snapshot + ".gone"

	tests := []struct {
		name              string
		installed, loaded bool
		record            backupRecord
		want              string
	}{
		{"healthy", true, true, good, ""},
		{"not installed", false, false, good, "not installed"},
		{"not loaded", true, false, good, "not loaded"},
		{"failed run", true, true, failed, "last run failed"},
		{"stale", true, true, stale, "older than 26 hours"},
		{"snapshot gone", true, true, gone, "cannot be read"},
		{"never run", true, true, backupRecord{}, "no snapshot"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := strings.Join(backupProblems(tt.installed, tt.loaded, tt.record, now), "; ")
			if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
				t.Fatalf("problems = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReportBackupStatus(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	var calls []string
	if _, err := installBackupAgent(t.Context(), fakeLaunchctl(&calls), "/usr/local/bin/tix"); err != nil {
		t.Fatalf("install: %v", err)
	}
	now := time.Now().UTC()
	record := backupRecord{RanAt: now, Snapshot: filepath.Join(home, "snapshot.db"), SnapshotAt: now}
	if err := os.WriteFile(record.Snapshot, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeBackupRecord(filepath.Join(home, ".tix", "backup-status.json"), record); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	if err := reportBackupStatus(t.Context(), fakeLaunchctl(&calls), &out, now); err != nil {
		t.Fatalf("status: %v\n%s", err, out.String())
	}
	for _, want := range []string{now.Format(time.RFC3339) + " (verified)", "health:        healthy"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status is missing %q:\n%s", want, out.String())
		}
	}
	if err := reportBackupStatus(t.Context(), fakeLaunchctl(&calls), io.Discard, now.Add(48*time.Hour)); err == nil {
		t.Error("a stale snapshot did not make status fail")
	}
}
