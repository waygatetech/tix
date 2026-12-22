---
ticket: ti-fbf3
concepts: [backups]
new_concepts: []
paths:
  - cmd/launchd.go
  - cmd/web_service.go
  - cmd/backup.go
  - cmd/backup_service.go
  - cmd/backup_service_test.go
  - e2e.sh
  - README.md
contracts_changed:
  - "CLI: new `tix backup install|uninstall|status`, plus a hidden `tix backup run` that the agent calls"
  - "`tix backup status` exits 1 when unhealthy"
  - "Files: ~/Library/LaunchAgents/tech.waygate.tix.backup.plist, ~/.tix/backup.log, ~/.tix/backup-status.json"
acceptance:
  - "Install creates ~/Library/LaunchAgents if missing and writes a well-formed plist that runs `tix backup run` at 12:00 daily and at load"
  - "`tix backup run` records the time and snapshot path on success, and the error on failure while keeping the last successful snapshot"
  - "A failed run prints its error to stderr, which the plist sends to ~/.tix/backup.log, and `tix backup run` exits non-zero"
  - "`tix backup run` fails, without creating a database, when the database file is missing"
  - "Status prints the last snapshot time and whether it verified"
  - "Status reports unhealthy and exits 1 when the job is not installed or loaded, the last run failed, no snapshot is recorded, the snapshot file is gone, or it is older than 26h"
  - "Uninstall removes the plist and leaves snapshots in place"
tests: []
decisions:
  - q: Which database does the daily job back up?
    options:
      - "TIX_DB if set when you run install (saved in the plist), else ~/.tix/tix.db"
      - "Always ~/.tix/tix.db unless launchd's own environment sets TIX_DB, as the web agent does"
    recommend: "TIX_DB if set when you run install (saved in the plist), else ~/.tix/tix.db"
    why: "launchd does not see shell variables, so with the web agent's rule a TIX_DB user would have the wrong database backed up without noticing. Repo-local databases are not covered either way."
    ruling: "Brian: same as the web agent. The plist carries no TIX_DB."
---

## Approach

- Move the label-independent launchd pieces of `cmd/web_service.go` (platform
  check, plist path, target, XML escaping, launchctl runner) to
  `cmd/launchd.go`. The web agent's behavior is unchanged.
- `cmd/backup_service.go` holds install, uninstall, status and run. Functions
  that call launchctl take the runner as a parameter, so tests never touch the
  real launchd domain.
- `run` opens the database itself (no repo lookup), so an open or migration
  failure is recorded too. It calls `tix.Backup` with 14-day retention and
  writes the status file atomically.
- Install boots out any old job, bootstraps, then kickstarts.

Estimate: about 420 lines including tests, above the ticket's 220 because of
the launchd extraction and the failure record.
