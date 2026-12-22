---
ticket: ti-ccc2
concepts: [schema]
new_concepts: [backups]
paths:
  - internal/tix/backup.go
  - internal/tix/backup_test.go
  - internal/tix/db.go
  - internal/tix/db_test.go
  - cmd/backup.go
  - e2e.sh
  - README.md
  - concepts.yaml
contracts_changed:
  - "CLI: new `tix backup [--keep-days N]` command"
  - "Files: snapshots under ~/.backups/tix/{snapshots,pre-migration}/"
  - "Behavior: opening a non-empty database with pending migrations fails if it cannot be snapshotted and verified"
acceptance:
  - A snapshot taken while another connection is writing passes verification
  - When the pre-migration snapshot or its verification fails, user_version is unchanged and the command errors
  - An empty database migrates without creating a snapshot
  - Pruning removes routine snapshots older than the retention and leaves newer ones, pre-migration ones, and unrelated files
  - Verification succeeds on a copy of a snapshot alone in a directory, with no -wal or -shm file
  - Backup directories are 0700 and snapshot files 0600
tests:
  - internal/tix/backup_test.go
decisions:
  - q: How is routine retention configured?
    options: ["--keep-days flag, default 14", "TIX_BACKUP_KEEP_DAYS environment variable"]
    recommend: "--keep-days flag, default 14"
    why: The scheduler ticket can pass it in its command line, and there is no hidden state.
  - q: How are snapshots of different databases (global and repo-local) told apart?
    options: ["short hash of the database path in the file name", "timestamp only"]
    recommend: "short hash of the database path in the file name"
    why: All databases share one backup directory, so restoring the wrong one would otherwise be easy.
---

Estimated size: about 400 lines including tests and docs.

Rulings (Brian, 2026-12-22): retention is the `--keep-days` flag, default 14;
snapshot names carry a short hash of the database path.

- `internal/tix/backup.go`: `VACUUM INTO` a pre-created 0600 temporary file,
  verify it (`integrity_check`, `user_version` equals the source's), then
  rename to its final name. A failed snapshot is removed and never carries a
  final name. Verification opens with `mode=rw`, not immutable as first
  planned: on a read-only or immutable open, `integrity_check` reports `ok`
  without testing CHECK constraints.
- `migrate()` takes a pre-migration snapshot when migrations are pending and
  the database has at least one table.
- Pruning runs after a successful `tix backup`, matches only routine snapshot
  names, and reads age from the timestamp in the name.
- Package tests set `HOME` to a temporary directory in `TestMain`, because
  existing migration tests would otherwise write to the real `~/.backups`.
- README gets the command and manual restore steps.
