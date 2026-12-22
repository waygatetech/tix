package tix

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestMain gives the package a throwaway HOME: any test that migrates a
// non-empty database writes a snapshot under it.
func TestMain(m *testing.M) {
	os.Exit(runWithTempHome(m))
}

func runWithTempHome(m *testing.M) int {
	home, err := os.MkdirTemp("", "tix-test-home-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "creating test home:", err)
		return 1
	}
	defer func() {
		if err := os.RemoveAll(home); err != nil {
			fmt.Fprintln(os.Stderr, "removing test home:", err)
		}
	}()
	if err := os.Setenv("HOME", home); err != nil {
		fmt.Fprintln(os.Stderr, "setting test home:", err)
		return 1
	}
	return m.Run()
}

func snapshotsIn(t *testing.T, home, kind string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(home, ".backups", "tix", kind, "*"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	return paths
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s mode = %o, want %o", path, got, want)
	}
}

func TestBackupWhileAnotherConnectionWrites(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	setupTestDB(t)

	writer, err := sql.Open("sqlite", dsn(DBPath()))
	if err != nil {
		t.Fatalf("open writer: %v", err)
	}
	defer writer.Close()
	insert := func() error {
		_, err := writer.Exec(`CREATE TABLE IF NOT EXISTS noise (body BLOB);
			INSERT INTO noise VALUES (randomblob(4096));`)
		return err
	}
	if err := insert(); err != nil {
		t.Fatalf("first write: %v", err)
	}

	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if err := insert(); err != nil {
				done <- err
				return
			}
		}
	}()

	var path string
	for range 5 {
		result, err := Backup(context.Background(), time.Hour)
		if err != nil {
			t.Errorf("Backup: %v", err)
			break
		}
		path = result.Path
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatalf("concurrent write: %v", err)
	}
	if path == "" {
		t.Fatal("no snapshot written")
	}

	assertMode(t, path, 0600)
	assertMode(t, filepath.Dir(path), 0700)
	assertMode(t, filepath.Dir(filepath.Dir(path)), 0700)

	// A lone copy has no -wal or -shm file to lean on.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	copied := filepath.Join(t.TempDir(), "copy.db")
	if err := os.WriteFile(copied, data, 0600); err != nil {
		t.Fatalf("write copy: %v", err)
	}
	if err := verifySnapshot(context.Background(), copied, len(migrations)); err != nil {
		t.Errorf("verify standalone copy: %v", err)
	}
}

func TestVerifySnapshotRejects(t *testing.T) {
	garbage := filepath.Join(t.TempDir(), "garbage.db")
	if err := os.WriteFile(garbage, []byte("not a database, just some text"), 0600); err != nil {
		t.Fatalf("write: %v", err)
	}
	empty := filepath.Join(t.TempDir(), "empty.db")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatalf("write: %v", err)
	}

	tests := []struct {
		name    string
		path    string
		version int
	}{
		{name: "missing file", path: filepath.Join(t.TempDir(), "absent.db")},
		{name: "not a database", path: garbage},
		{name: "wrong schema version", path: empty, version: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := verifySnapshot(context.Background(), tt.path, tt.version); err == nil {
				t.Error("verifySnapshot() = nil, want an error")
			}
		})
	}
}

func TestMigrateSnapshotsNonEmptyDatabaseOnly(t *testing.T) {
	tests := []struct {
		name string
		seed func(t *testing.T)
		want int
	}{
		{name: "empty database", seed: func(t *testing.T) { setupTestDB(t) }, want: 0},
		{name: "database with data", seed: func(t *testing.T) { seedLegacyDB(t, 1, `SELECT 1`) }, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			tt.seed(t)

			got := snapshotsIn(t, home, preMigrationDir)
			if len(got) != tt.want {
				t.Fatalf("pre-migration snapshots = %v, want %d", got, tt.want)
			}
			for _, path := range got {
				if err := verifySnapshot(context.Background(), path, 1); err != nil {
					t.Errorf("snapshot is not of the old schema: %v", err)
				}
			}
		})
	}
}

func TestMigrateStopsWhenBackupFails(t *testing.T) {
	tests := []struct {
		name string
		// sabotage makes the next backup fail.
		sabotage func(t *testing.T, home string)
	}{
		{
			name: "snapshot cannot be written",
			sabotage: func(t *testing.T, home string) {
				if err := os.WriteFile(filepath.Join(home, ".backups"), nil, 0600); err != nil {
					t.Fatalf("block backup directory: %v", err)
				}
			},
		},
		{
			name: "snapshot fails verification",
			sabotage: func(t *testing.T, home string) {
				_, err := db.Exec(`CREATE TABLE broken (n INTEGER CHECK (n > 0));
					PRAGMA ignore_check_constraints = ON;
					INSERT INTO broken VALUES (-1);
					PRAGMA ignore_check_constraints = OFF;`)
				if err != nil {
					t.Fatalf("corrupt database: %v", err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			setupTestDB(t)
			tt.sabotage(t, home)

			original := migrations
			t.Cleanup(func() { migrations = original })
			migrations = append(slices.Clone(original), `CREATE TABLE added (n INTEGER)`)

			if err := migrate(); err == nil {
				t.Fatal("migrate() = nil, want a backup error")
			}
			version, err := schemaVersion()
			if err != nil {
				t.Fatalf("schemaVersion: %v", err)
			}
			if version != len(original) {
				t.Errorf("user_version = %d, want %d", version, len(original))
			}
			if left := snapshotsIn(t, home, preMigrationDir); len(left) != 0 {
				t.Errorf("failed backup left files: %v", left)
			}
		})
	}
}

func TestBackupPrunesOnlyOldRoutineSnapshots(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	setupTestDB(t)

	old := time.Now().UTC().Add(-15 * 24 * time.Hour).Format(stampLayout)
	recent := time.Now().UTC().Add(-13 * 24 * time.Hour).Format(stampLayout)
	tests := []struct {
		name   string
		kind   string
		file   string
		pruned bool
	}{
		{name: "old routine", kind: routineDir, file: "tix-0123abcd-" + old + ".db", pruned: true},
		{name: "recent routine", kind: routineDir, file: "tix-0123abcd-" + recent + ".db"},
		{name: "old pre-migration", kind: preMigrationDir, file: "tix-0123abcd-v3-" + old + ".db"},
		{name: "old pre-migration among routine", kind: routineDir, file: "tix-0123abcd-v3-" + old + ".db"},
		{name: "unrelated file", kind: routineDir, file: "notes-" + old + ".db"},
	}
	for _, tt := range tests {
		dir, err := backupDir(tt.kind)
		if err != nil {
			t.Fatalf("backupDir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, tt.file), nil, 0600); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	if _, err := Backup(context.Background(), 14*24*time.Hour); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := os.Stat(filepath.Join(home, ".backups", "tix", tt.kind, tt.file))
			if pruned := os.IsNotExist(err); pruned != tt.pruned {
				t.Errorf("pruned = %t, want %t (stat error: %v)", pruned, tt.pruned, err)
			}
		})
	}
}
