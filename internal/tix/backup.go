package tix

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

const (
	routineDir      = "snapshots"
	preMigrationDir = "pre-migration"
	// stampLayout is the UTC time in a snapshot's name. Pruning reads a
	// snapshot's age from it, since copying a file can reset its mtime.
	stampLayout = "20060102T150405.000000000Z"
)

// BackupResult names the snapshot a backup wrote and the old ones it removed.
type BackupResult struct {
	Path   string
	Pruned []string
}

// Backup writes a verified snapshot of the open database and then removes
// routine snapshots older than keep. Path is set whenever the snapshot was
// written, even if pruning then failed.
func Backup(ctx context.Context, keep time.Duration) (BackupResult, error) {
	var result BackupResult
	version, err := schemaVersion()
	if err != nil {
		return result, fmt.Errorf("reading schema version: %w", err)
	}
	id, err := databaseID()
	if err != nil {
		return result, err
	}
	now := time.Now().UTC()
	name := fmt.Sprintf("tix-%s-%s.db", id, now.Format(stampLayout))
	result.Path, err = writeSnapshot(ctx, routineDir, name, version)
	if err != nil {
		return result, err
	}
	result.Pruned, err = pruneSnapshots(filepath.Dir(result.Path), now.Add(-keep))
	if err != nil {
		return result, fmt.Errorf("pruning old snapshots: %w", err)
	}
	return result, nil
}

// backupBeforeMigration snapshots a database that is about to be migrated from
// version. A database with no tables has nothing to lose and is skipped.
func backupBeforeMigration(ctx context.Context, version int) error {
	var tables int
	err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`,
	).Scan(&tables)
	if err != nil {
		return fmt.Errorf("checking for existing tables: %w", err)
	}
	if tables == 0 {
		return nil
	}
	id, err := databaseID()
	if err != nil {
		return err
	}
	name := fmt.Sprintf("tix-%s-v%d-%s.db", id, version, time.Now().UTC().Format(stampLayout))
	_, err = writeSnapshot(ctx, preMigrationDir, name, version)
	return err
}

// databaseID is a short hash of the database's path. Every database shares one
// backup directory, so snapshot names need it to say which one they came from.
func databaseID() (string, error) {
	path, err := filepath.Abs(dbPath())
	if err != nil {
		return "", fmt.Errorf("resolving database path: %w", err)
	}
	sum := sha256.Sum256([]byte(path))
	return fmt.Sprintf("%x", sum[:4]), nil
}

// writeSnapshot copies the open database to ~/.backups/tix/<kind>/<name>. The
// copy is built under a temporary name and only renamed once it verifies, so a
// file with a snapshot's name is always a good one.
func writeSnapshot(ctx context.Context, kind, name string, version int) (path string, err error) {
	dir, err := backupDir(kind)
	if err != nil {
		return "", err
	}
	// CreateTemp makes an empty 0600 file, which VACUUM INTO accepts as its
	// target, so the data is never readable by others.
	tmp, err := os.CreateTemp(dir, ".snapshot-*.tmp")
	if err != nil {
		return "", fmt.Errorf("creating snapshot file: %w", err)
	}
	defer func() {
		if closeErr := tmp.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("closing snapshot file: %w", closeErr)
		}
		// After a successful rename there is nothing left to remove.
		if removeErr := os.Remove(tmp.Name()); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("removing unfinished snapshot: %w", removeErr))
		}
	}()

	// VACUUM INTO reads one consistent view of the database, including what is
	// still in the WAL, without blocking writers.
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp.Name()); err != nil {
		return "", fmt.Errorf("writing snapshot: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return "", fmt.Errorf("syncing snapshot: %w", err)
	}
	if err := verifySnapshot(ctx, tmp.Name(), version); err != nil {
		return "", fmt.Errorf("verifying snapshot: %w", err)
	}
	path = filepath.Join(dir, name)
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", fmt.Errorf("naming snapshot: %w", err)
	}
	return path, nil
}

// backupDir creates ~/.backups/tix/<kind> and makes it and its parent private,
// including when they already existed with looser permissions.
func backupDir(kind string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding home directory: %w", err)
	}
	root := filepath.Join(home, ".backups", "tix")
	dir := filepath.Join(root, kind)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", fmt.Errorf("creating backup directory: %w", err)
	}
	for _, d := range []string{root, dir} {
		if err := os.Chmod(d, 0700); err != nil {
			return "", fmt.Errorf("restricting backup directory: %w", err)
		}
	}
	return dir, nil
}

// verifySnapshot checks that path opens, passes SQLite's integrity check, and
// is at schema version. It needs no -wal or -shm file beside path, and mode=rw
// keeps a missing file from being created.
//
// The open is writable although nothing is written: on a read-only or
// immutable open, integrity_check reports "ok" without testing CHECK
// constraints.
func verifySnapshot(ctx context.Context, path string, version int) (err error) {
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw"}
	snapshot, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return fmt.Errorf("opening %s: %w", path, err)
	}
	defer func() {
		if closeErr := snapshot.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("closing %s: %w", path, closeErr)
		}
	}()

	var result string
	if err := snapshot.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&result); err != nil {
		return fmt.Errorf("checking integrity of %s: %w", path, err)
	}
	if result != "ok" {
		return fmt.Errorf("integrity check of %s failed: %s", path, result)
	}
	var got int
	if err := snapshot.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&got); err != nil {
		return fmt.Errorf("reading schema version of %s: %w", path, err)
	}
	if got != version {
		return fmt.Errorf("%s has schema version %d, want %d", path, got, version)
	}
	return nil
}

// pruneSnapshots removes the routine snapshots in dir taken before cutoff and
// returns their paths. Anything not named like a routine snapshot is left alone.
func pruneSnapshots(dir string, cutoff time.Time) ([]string, error) {
	routine := regexp.MustCompile(`^tix-[0-9a-f]{8}-(\d{8}T\d{6}\.\d{9}Z)\.db$`)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", dir, err)
	}
	var pruned []string
	for _, entry := range entries {
		match := routine.FindStringSubmatch(entry.Name())
		if match == nil || !entry.Type().IsRegular() {
			continue
		}
		taken, err := time.Parse(stampLayout, match[1])
		if err != nil {
			return pruned, fmt.Errorf("reading the time of %s: %w", entry.Name(), err)
		}
		if !taken.Before(cutoff) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		// A concurrent backup may have pruned it first.
		if err := os.Remove(path); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return pruned, fmt.Errorf("removing %s: %w", path, err)
		}
		pruned = append(pruned, path)
	}
	return pruned, nil
}
