package tix

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type Ticket struct {
	ID       string `json:"id,omitempty"`
	Title    string `json:"title"`
	Body     string `json:"body,omitempty"`
	Status   string `json:"status"`
	Priority int    `json:"priority"`
	Project  string `json:"project"`
	// Order is the internal rank used to order tickets within a priority. It is
	// hidden from normal JSON output, but the CLI can expose it when a caller
	// explicitly asks for --fields order.
	Order int `json:"-"`
	// ParentID groups this ticket under an epic: the id of another ticket in
	// the same project, or nil when this ticket has no parent.
	ParentID *string `json:"parent_id,omitempty"`
	// SplitFromID is the ticket this one was split off from, in the same
	// project, or nil when it was not filed as part of a split.
	SplitFromID *string `json:"split_from_id,omitempty"`
	// EstimatedLines is the author's estimate of lines changed, tests included,
	// and ActualLines what tix done measured. Each is nil when unknown.
	EstimatedLines *int `json:"estimated_lines,omitempty"`
	ActualLines    *int `json:"actual_lines,omitempty"`
	// DependsOnIDs are tickets that must be done before this ticket is ready.
	DependsOnIDs []string `json:"depends_on,omitempty"`
	// BlockedByIDs is the unfinished subset of DependsOnIDs.
	BlockedByIDs []string `json:"blocked_by,omitempty"`
	// Plan is the cached frontmatter of the ticket's repo plan, loaded by Show
	// only; nil when no plan has been indexed.
	Plan *Plan `json:"plan,omitempty"`
	// Leases are the concepts this ticket holds, loaded by StaleTickets only so
	// a crashed agent's claims are visible where it is recovered.
	Leases []string `json:"leases,omitempty"`
	// Concepts are the concepts and new_concepts the ticket's cached plan
	// declares, loaded by ListTickets only.
	Concepts []string `json:"concepts,omitempty"`
	// CreatedAt and UpdatedAt are stored UTC, and UpdatedAt moves on every
	// write, so how long a ticket has sat in its current status is answerable.
	CreatedAt time.Time `json:"created_at,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// ticketColumns is the select list every ticket read shares, paired with
// scanTicket below: a column added to one and not the other is a scan error at
// runtime, so they are kept next to each other.
const ticketColumns = `id, title, body, status, priority, order_rank, project, parent_id, split_from, estimated_lines, actual_lines, created_at, updated_at`

// scanTicket reads one row of ticketColumns. It takes the Scan method rather
// than a row type so both *sql.Row and *sql.Rows can be handed to it.
func scanTicket(scan func(...any) error) (Ticket, error) {
	var ticket Ticket
	var parentID, splitFrom sql.NullString
	var updatedAt sql.NullTime
	var estimated, actual sql.NullInt64
	err := scan(&ticket.ID, &ticket.Title, &ticket.Body, &ticket.Status,
		&ticket.Priority, &ticket.Order, &ticket.Project, &parentID, &splitFrom,
		&estimated, &actual, &ticket.CreatedAt, &updatedAt)
	if err != nil {
		return ticket, err
	}
	if estimated.Valid {
		n := int(estimated.Int64)
		ticket.EstimatedLines = &n
	}
	if actual.Valid {
		n := int(actual.Int64)
		ticket.ActualLines = &n
	}
	if parentID.Valid {
		ticket.ParentID = &parentID.String
	}
	if splitFrom.Valid {
		ticket.SplitFromID = &splitFrom.String
	}
	// updated_at was added after created_at and remains nullable in SQLite.
	// Treat a NULL left by a legacy or direct insert as an untouched ticket.
	if updatedAt.Valid {
		ticket.UpdatedAt = updatedAt.Time
	} else {
		ticket.UpdatedAt = ticket.CreatedAt
	}
	return ticket, nil
}

type ProjectSummary struct {
	Project string `json:"project"`
	// Key is the prefix the project's ticket IDs display with, derived from the
	// name unless it was pinned.
	Key          string         `json:"key"`
	RepoPath     string         `json:"repo_path,omitempty"`
	StatusCounts map[string]int `json:"status_counts"`
	Total        int            `json:"total"`
}

type ListOptions struct {
	Project string
	ShowAll bool
	Status  string
	// Query keeps only tickets whose title or body contains it, ignoring case.
	// An empty query filters nothing.
	Query    string
	Priority *int
	Limit    int
	// ParentID, when set, keeps only tickets grouped under this parent
	// ticket (its children), instead of every ticket in the project.
	ParentID *string
	// Concepts, when set, keeps only tickets whose cached plan declares any
	// of them in concepts or new_concepts.
	Concepts []string
}

// NewTicket runs every check Add runs and returns the ticket Add would insert,
// without writing anything. It has no id or timestamps yet.
func NewTicket(title, body string, priority int, project string, parentID *string, dependsOnIDs ...string) (Ticket, error) {
	return NewTicketSplit(title, body, priority, project, parentID, nil, dependsOnIDs...)
}

// NewTicketSplit is NewTicket for a ticket filed as a piece of splitFrom, which
// must be a ticket in the same project. A nil splitFrom is a plain NewTicket.
func NewTicketSplit(title, body string, priority int, project string, parentID, splitFrom *string, dependsOnIDs ...string) (Ticket, error) {
	return NewTicketEstimated(title, body, priority, project, parentID, splitFrom, nil, dependsOnIDs...)
}

// NewTicketEstimated is NewTicketSplit for a ticket whose author estimated how
// many lines it will change. A nil estimatedLines records no estimate.
func NewTicketEstimated(title, body string, priority int, project string, parentID, splitFrom *string, estimatedLines *int, dependsOnIDs ...string) (Ticket, error) {
	if priority < 0 || priority > 5 {
		return Ticket{}, violation("priority-range", "priority must be between 0 and 5, got %d", priority)
	}
	if estimatedLines != nil && *estimatedLines < 0 {
		return Ticket{}, fmt.Errorf("estimated lines must not be negative, got %d", *estimatedLines)
	}
	project, err := ResolveProject(project)
	if err != nil {
		return Ticket{}, err
	}
	if parentID != nil {
		if err := checkParent(*parentID, project); err != nil {
			return Ticket{}, err
		}
	}
	if splitFrom != nil {
		if err := checkSplitFrom(*splitFrom, project); err != nil {
			return Ticket{}, err
		}
	}
	if err := checkDependencies("", project, dependsOnIDs); err != nil {
		return Ticket{}, err
	}
	status := "open"
	if blocked, err := hasUnfinishedDependencies(dependsOnIDs); err != nil {
		return Ticket{}, err
	} else if blocked {
		status = "blocked"
	}
	return Ticket{
		Title:        title,
		Body:         body,
		Status:       status,
		Priority:     priority,
		Project:      project,
		ParentID:     parentID,
		SplitFromID:  splitFrom,
		DependsOnIDs: dependsOnIDs,

		EstimatedLines: estimatedLines,
	}, nil
}

func Add(title, body string, priority int, project string, parentID *string, dependsOnIDs ...string) (string, error) {
	return AddSplit(title, body, priority, project, parentID, nil, dependsOnIDs...)
}

// AddSplit is Add for a ticket filed as a piece of splitFrom; see NewTicketSplit.
func AddSplit(title, body string, priority int, project string, parentID, splitFrom *string, dependsOnIDs ...string) (string, error) {
	return AddEstimated(title, body, priority, project, parentID, splitFrom, nil, dependsOnIDs...)
}

// AddEstimated is AddSplit for a ticket whose author estimated its changed
// lines; see NewTicketEstimated.
func AddEstimated(title, body string, priority int, project string, parentID, splitFrom *string, estimatedLines *int, dependsOnIDs ...string) (string, error) {
	ticket, err := NewTicketEstimated(title, body, priority, project, parentID, splitFrom, estimatedLines, dependsOnIDs...)
	if err != nil {
		return "", err
	}
	status, project := ticket.Status, ticket.Project

	var maxRank int
	db.QueryRow(`SELECT COALESCE(MAX(order_rank), 0) FROM tickets`).Scan(&maxRank)

	tx, err := db.Begin()
	if err != nil {
		return "", fmt.Errorf("beginning add transaction: %w", err)
	}
	defer tx.Rollback()

	id := uuid.NewString()
	if _, err := tx.Exec(
		`INSERT INTO tickets (id, title, body, status, priority, order_rank, project, parent_id, split_from, estimated_lines, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)`,
		id, title, body, status, priority, maxRank+1, project, nullableString(parentID), nullableString(splitFrom), nullableInt(estimatedLines),
	); err != nil {
		return "", fmt.Errorf("inserting ticket: %w", err)
	}
	if err := replaceDependencies(tx, id, dependsOnIDs); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("committing add: %w", err)
	}
	return id, nil
}

func noSuchTicket(id any) error {
	return fmt.Errorf("no such ticket: %v (database: %s)", id, DBPath())
}

// checkParent reports whether id can be used as a parent for a ticket in
// project: the ticket must exist and belong to the same project, since a
// child grouped under a parent in another project's backlog would be
// invisible to anyone scoped to either one. Epics are one level deep, so the
// parent must not have a parent of its own: nested epics make concept leases
// conflict, since the plan's epic exemption covers only one ticket.
func checkParent(id string, project string) error {
	var parentProject string
	var grandparent sql.NullString
	if err := db.QueryRow(`SELECT project, parent_id FROM tickets WHERE id = ?`, id).Scan(&parentProject, &grandparent); err != nil {
		return noSuchTicket(id)
	}
	if parentProject != project {
		return fmt.Errorf("parent ticket %s belongs to project %q, not %q", id, parentProject, project)
	}
	if grandparent.Valid {
		return fmt.Errorf("ticket %s is already a child of %s, and epics are one level deep: to split a child, add the new tickets under the same epic %s, as its siblings", id, grandparent.String, grandparent.String)
	}
	return nil
}

// checkSplitFrom reports whether id can be recorded as the origin of a split
// ticket in project: it must exist and belong to the same project.
func checkSplitFrom(id string, project string) error {
	var origin string
	if err := db.QueryRow(`SELECT project FROM tickets WHERE id = ?`, id).Scan(&origin); err != nil {
		return noSuchTicket(id)
	}
	if origin != project {
		return fmt.Errorf("split-from ticket %s belongs to project %q, not %q", id, origin, project)
	}
	return nil
}

// descendsFrom reports whether candidate is id itself or anywhere in id's
// chain of descendants, walking down through parent_id links. Making a
// ticket's own descendant its parent is what would create a cycle, so Edit
// checks this before accepting a new parent_id. The depth cap keeps a
// pathological chain from recursing forever.
func descendsFrom(candidate, id string) (bool, error) {
	return descendsFromDepth(candidate, id, 0)
}

func descendsFromDepth(candidate, id string, depth int) (bool, error) {
	if candidate == id {
		return true, nil
	}
	if depth > 1000 {
		return false, fmt.Errorf("ticket %s's parent chain is too deep to check", id)
	}
	rows, err := db.Query(`SELECT id FROM tickets WHERE parent_id = ?`, id)
	if err != nil {
		return false, err
	}
	var children []string
	for rows.Next() {
		var child string
		if err := rows.Scan(&child); err != nil {
			rows.Close()
			return false, err
		}
		children = append(children, child)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, child := range children {
		if ok, err := descendsFromDepth(candidate, child, depth+1); err != nil {
			return false, err
		} else if ok {
			return true, nil
		}
	}
	return false, nil
}

func checkDependencies(id string, project string, dependsOnIDs []string) error {
	seen := map[string]bool{}
	for _, depID := range dependsOnIDs {
		if depID == id && id != "" {
			return errors.New("a ticket cannot depend on itself")
		}
		if seen[depID] {
			return fmt.Errorf("duplicate dependency: %s", depID)
		}
		seen[depID] = true

		var depProject string
		if err := db.QueryRow(`SELECT project FROM tickets WHERE id = ?`, depID).Scan(&depProject); err != nil {
			return noSuchTicket(depID)
		}
		if depProject != project {
			return fmt.Errorf("dependency ticket %s belongs to project %q, not %q", depID, depProject, project)
		}
		if id != "" {
			if cyclic, err := dependsOn(depID, id); err != nil {
				return err
			} else if cyclic {
				return fmt.Errorf("depending on %s would create a cycle", depID)
			}
		}
	}
	return nil
}

func dependsOn(ticketID, targetID string) (bool, error) {
	return dependsOnDepth(ticketID, targetID, 0)
}

func dependsOnDepth(ticketID, targetID string, depth int) (bool, error) {
	if ticketID == targetID {
		return true, nil
	}
	if depth > 1000 {
		return false, fmt.Errorf("ticket %s's dependency chain is too deep to check", ticketID)
	}
	rows, err := db.Query(`SELECT depends_on_id FROM ticket_dependencies WHERE ticket_id = ?`, ticketID)
	if err != nil {
		return false, err
	}
	var dependencies []string
	for rows.Next() {
		var depID string
		if err := rows.Scan(&depID); err != nil {
			rows.Close()
			return false, err
		}
		dependencies = append(dependencies, depID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, depID := range dependencies {
		if ok, err := dependsOnDepth(depID, targetID, depth+1); err != nil {
			return false, err
		} else if ok {
			return true, nil
		}
	}
	return false, nil
}

func hasUnfinishedDependencies(dependsOnIDs []string) (bool, error) {
	for _, depID := range dependsOnIDs {
		var status string
		if err := db.QueryRow(`SELECT status FROM tickets WHERE id = ?`, depID).Scan(&status); err != nil {
			return false, noSuchTicket(depID)
		}
		if status != "done" {
			return true, nil
		}
	}
	return false, nil
}

type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func replaceDependencies(exec sqlExecer, id string, dependsOnIDs []string) error {
	if _, err := exec.Exec(`DELETE FROM ticket_dependencies WHERE ticket_id = ?`, id); err != nil {
		return err
	}
	for _, depID := range dependsOnIDs {
		if _, err := exec.Exec(
			`INSERT INTO ticket_dependencies (ticket_id, depends_on_id) VALUES (?, ?)`,
			id, depID,
		); err != nil {
			return err
		}
	}
	return nil
}

// nullableString turns a possibly-nil *string into the value database/sql
// sends for a NULL column.
func nullableString(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullableInt(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func Bump(id string, priority int) (string, int, error) {
	res, err := db.Exec(`UPDATE tickets SET priority = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, priority, id)
	if err != nil {
		return "", 0, fmt.Errorf("update failed: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return "", 0, noSuchTicket(id)
	}
	return id, priority, nil
}

// Reorder assigns fresh, consecutive order_rank values to the given tickets in
// the order listed, placing them after every existing order_rank so the
// sequence is unambiguous without disturbing tickets left out of the call.
// Tickets still tie-break by priority first, so a custom sequence is only
// visible among tickets that share a priority.
func Reorder(ids []string) error {
	if len(ids) == 0 {
		return errors.New("no tickets given")
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return fmt.Errorf("duplicate ticket: %s", id)
		}
		seen[id] = true
	}

	values := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids)*2+1)
	for i, id := range ids {
		values = append(values, `(?, ?)`)
		args = append(args, id, i+1)
	}
	args = append(args, len(ids))

	query := `WITH input(id, seq) AS (VALUES ` + strings.Join(values, `, `) + `),
		base(rank) AS (SELECT COALESCE(MAX(order_rank), 0) FROM tickets),
		matched(count) AS (SELECT COUNT(*) FROM tickets WHERE id IN (SELECT id FROM input))
	UPDATE tickets
	SET order_rank = (SELECT rank FROM base) + (SELECT seq FROM input WHERE input.id = tickets.id),
		updated_at = CURRENT_TIMESTAMP
	WHERE id IN (SELECT id FROM input)
		AND (SELECT count FROM matched) = ?`
	res, err := db.Exec(query, args...)
	if err != nil {
		return fmt.Errorf("update failed: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == int64(len(ids)) {
		return nil
	}
	for _, id := range ids {
		var exists int
		if err := db.QueryRow(`SELECT 1 FROM tickets WHERE id = ?`, id).Scan(&exists); err != nil {
			return noSuchTicket(id)
		}
	}
	return fmt.Errorf("reorder changed %d tickets, want %d", n, len(ids))
}

func Done(id string) error {
	return closeTicket(id, nil, nil, nil)
}

// closeTicket marks id done, recording attempt alongside when it came through
// the done hook, and commit as the done event's data when known. actualLines,
// when non-nil, is stored as the ticket's measured size.
//
// Closing a parent's last unfinished child closes the parent too, unless
// holdReason says otherwise, in which case the reason is noted on the parent
// and printed to stderr.
func closeTicket(id string, attempt *doneAttempt, commit *doneCommit, actualLines *int) error {
	return closeRecording(id, attempt, commit, actualLines, nil)
}

// closeRecording is closeTicket, also recording override, when non-nil, ahead
// of the done event in the same transaction.
func closeRecording(id string, attempt *doneAttempt, commit *doneCommit, actualLines *int, override *overrideEvent) error {
	planPaths, err := ancestorPlanPaths(id)
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if override != nil {
		// Checked here so a close that lands first is not counted again.
		var status string
		if err := tx.QueryRow(`SELECT status FROM tickets WHERE id = ?`, id).Scan(&status); err != nil {
			return fmt.Errorf("checking the status of %s: %w", id, err)
		}
		if status == "done" {
			return fmt.Errorf("ticket %s is already done", id)
		}
	}
	res, err := tx.Exec(`UPDATE tickets SET status = 'done', actual_lines = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, nullableInt(actualLines), id)
	if err != nil {
		return fmt.Errorf("update failed: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return noSuchTicket(id)
	}
	if attempt != nil {
		if err := recordEvent(tx, id, "done_attempt", attempt); err != nil {
			return err
		}
	}
	if override != nil {
		if err := recordEvent(tx, id, "override", override); err != nil {
			return err
		}
	}
	var data any
	if commit != nil {
		data = commit
	}
	if err := recordEvent(tx, id, "done", data); err != nil {
		return err
	}
	// held explains why a parent was left open, which also ends the climb.
	held := ""
	for doneID := id; ; {
		if err := unblockDependents(tx, doneID); err != nil {
			return err
		}
		var parentID string
		err := tx.QueryRow(`
			SELECT parent.id FROM tickets child
			JOIN tickets parent ON parent.id = child.parent_id
			WHERE child.id = ?
				AND parent.status != 'done'
				AND NOT EXISTS (
					SELECT 1 FROM tickets sibling
					WHERE sibling.parent_id = parent.id AND sibling.status != 'done'
				)`, doneID).Scan(&parentID)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return fmt.Errorf("close parent failed: %w", err)
		}
		reason, err := holdReason(tx, parentID, planPaths[parentID])
		if err != nil {
			return fmt.Errorf("checking whether to close parent %s: %w", parentID, err)
		}
		if reason != "" {
			held = fmt.Sprintf("parent %s left open: %s", parentID, reason)
			note := fmt.Sprintf("Left open when its last child %s closed: %s.", doneID, reason)
			if err := recordEvent(tx, parentID, "note", map[string]string{"body": note}); err != nil {
				return err
			}
			break
		}
		if _, err := tx.Exec(`UPDATE tickets SET status = 'done', updated_at = CURRENT_TIMESTAMP WHERE id = ?`, parentID); err != nil {
			return fmt.Errorf("close parent failed: %w", err)
		}
		if err := recordEvent(tx, parentID, "done", map[string]string{"closed_by": doneID}); err != nil {
			return err
		}
		doneID = parentID
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing close of %s: %w", id, err)
	}
	if held != "" {
		fmt.Fprintln(os.Stderr, held)
	}
	return nil
}

// ancestorPlanPaths maps each planned ancestor of id to its plan's default path
// in the main checkout. An epic planned in a worktree has an indexed path that
// disappears with the worktree. It runs before the close transaction because the
// database has a single connection.
func ancestorPlanPaths(id string) (map[string]string, error) {
	ticket, err := Show(id)
	if err != nil {
		return nil, err
	}
	paths := map[string]string{}
	seen := map[string]bool{id: true}
	for ticket.ParentID != nil && !seen[*ticket.ParentID] {
		seen[*ticket.ParentID] = true
		if ticket, err = Show(*ticket.ParentID); err != nil {
			return nil, fmt.Errorf("loading parent of %s: %w", id, err)
		}
		if ticket.Plan == nil {
			continue
		}
		// A project without a repo has no default path; holdReason then
		// reports the indexed path as unreadable.
		if path, err := DefaultPlanPath(ticket); err == nil {
			paths[ticket.ID] = path
		}
	}
	return paths, nil
}

// holdReason says why the parent id must not close with its last child, or ""
// when it may: it was never claimed, or its plan is approved. Any plan it has
// must also be unchanged since it was indexed and not awaiting review. A plan
// missing from its indexed path is read from fallback.
func holdReason(tx *sql.Tx, id string, fallback string) (string, error) {
	var claimed bool
	var raw sql.NullString
	// tix edit --status in_progress records no claim event, hence the status.
	if err := tx.QueryRow(`
		SELECT status = 'in_progress' OR EXISTS (
			SELECT 1 FROM ticket_events WHERE ticket_id = tickets.id AND event = 'claim'
		), plan FROM tickets WHERE id = ?`, id).Scan(&claimed, &raw); err != nil {
		return "", fmt.Errorf("loading claim and plan: %w", err)
	}
	const unapproved = "it was claimed and has no approved epic plan"
	if !raw.Valid {
		if claimed {
			return unapproved, nil
		}
		return "", nil
	}
	var plan Plan
	if err := json.Unmarshal([]byte(raw.String), &plan); err != nil {
		return "", fmt.Errorf("decoding cached plan: %w", err)
	}
	switch {
	case plan.Review == nil:
		return "its plan was never reviewed; run tix plan on it", nil
	case plan.Review.State == ReviewAwaiting:
		return "its plan awaits review", nil
	case claimed && plan.Review.State != ReviewApproved:
		return unapproved, nil
	}
	data, err := os.ReadFile(plan.Path)
	if errors.Is(err, fs.ErrNotExist) && fallback != "" {
		data, err = os.ReadFile(fallback)
	}
	if err != nil {
		return fmt.Sprintf("its plan cannot be read: %v", err), nil
	}
	hash, err := approvalHash(tx, id, data)
	if err != nil {
		return "", err
	}
	if plan.Review.Hash != hash {
		return "its plan or ticket changed since it was indexed", nil
	}
	return "", nil
}

// unblockDependents reopens blocked tickets whose last unfinished dependency
// was id.
func unblockDependents(exec sqlExecer, id string) error {
	if _, err := exec.Exec(`
		UPDATE tickets
		SET status = 'open', updated_at = CURRENT_TIMESTAMP
		WHERE status = 'blocked'
			AND id IN (SELECT ticket_id FROM ticket_dependencies WHERE depends_on_id = ?)
			AND NOT EXISTS (
				SELECT 1
				FROM ticket_dependencies td
				JOIN tickets dep ON dep.id = td.depends_on_id
				WHERE td.ticket_id = tickets.id
					AND dep.status != 'done'
			)`, id); err != nil {
		return fmt.Errorf("unblock dependents failed: %w", err)
	}
	return nil
}

// Reject records a human sending a plan or delivered work back: an in_progress
// or done ticket returns to in_progress with its cached plan, and so its
// leases. A done ticket's leases are re-checked, since another ticket may have
// planned the same concepts since it closed.
func Reject(id string, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errors.New("a reason is required")
	}
	ticket, err := Show(id)
	if err != nil {
		return err
	}
	if ticket.Status != "in_progress" && ticket.Status != "done" {
		return fmt.Errorf("ticket %s is %s; only in_progress or done tickets can be rejected", id, ticket.Status)
	}
	prefix, err := PrefixFor(ticket.Project)
	if err != nil {
		return err
	}
	shorts, err := ShortIDMap()
	if err != nil {
		return err
	}
	epicID := ""
	if ticket.Plan != nil && ticket.Plan.Epic != "" {
		if epicID, err = ResolveRef(ticket.Plan.Epic); err != nil {
			return fmt.Errorf("resolving epic %s: %w", ticket.Plan.Epic, err)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("beginning reject transaction: %w", err)
	}
	defer tx.Rollback()
	if ticket.Status == "done" && ticket.Plan != nil {
		if err := checkLeases(tx, ticket, prefix, shorts, epicID, *ticket.Plan); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE tickets SET status = 'in_progress', updated_at = CURRENT_TIMESTAMP WHERE id = ?`, id); err != nil {
		return fmt.Errorf("rejecting ticket: %w", err)
	}
	if err := recordEvent(tx, id, "reject", map[string]string{"reason": reason, "from": ticket.Status}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing reject: %w", err)
	}
	return nil
}

// Reopen records a done ticket found broken later. It returns to open with its
// cached plan cleared, so whoever claims it must plan again before holding
// leases.
func Reopen(id string, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errors.New("a reason is required")
	}
	ticket, err := Show(id)
	if err != nil {
		return err
	}
	if ticket.Status != "done" {
		return fmt.Errorf("ticket %s is %s; only done tickets can be reopened", id, ticket.Status)
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("beginning reopen transaction: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE tickets SET status = 'open', plan = NULL, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, id); err != nil {
		return fmt.Errorf("reopening ticket: %w", err)
	}
	if err := recordEvent(tx, id, "reopen", map[string]string{"reason": reason}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing reopen: %w", err)
	}
	return nil
}

func ListTickets(options ListOptions) ([]Ticket, error) {
	project, err := ResolveProject(options.Project)
	if err != nil {
		return nil, err
	}

	where := []string{`project = ?`}
	args := []any{project}
	if options.Status != "" {
		where = append(where, `status = ?`)
		args = append(args, options.Status)
	} else if !options.ShowAll {
		where = append(where, `status != 'done'`)
	}
	if options.Priority != nil {
		where = append(where, `priority = ?`)
		args = append(args, *options.Priority)
	}
	if term := strings.TrimSpace(options.Query); term != "" {
		where = append(where, `(title LIKE ? ESCAPE '\' OR body LIKE ? ESCAPE '\')`)
		pattern := likePattern(term)
		args = append(args, pattern, pattern)
	}
	if options.ParentID != nil {
		where = append(where, `parent_id = ?`)
		args = append(args, *options.ParentID)
	}
	if len(options.Concepts) > 0 {
		where = append(where, `EXISTS (SELECT 1 FROM `+planConcepts+` WHERE c.value IN (?`+strings.Repeat(`, ?`, len(options.Concepts)-1)+`))`)
		for _, concept := range options.Concepts {
			args = append(args, concept)
		}
	}
	query := `SELECT ` + ticketColumns + ` FROM tickets WHERE ` + strings.Join(where, ` AND `) + ` ORDER BY priority ASC, order_rank ASC`
	if options.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, options.Limit)
	}

	tickets, err := queryTickets(query, args...)
	if err != nil {
		return nil, err
	}
	if err := hydrateConcepts(project, tickets); err != nil {
		return nil, err
	}
	return tickets, nil
}

// planConcepts expands the outer tickets row's cached plan into one row per
// declared concept, as c.value.
const planConcepts = `(VALUES ('$.concepts'), ('$.new_concepts')) p, json_each(tickets.plan, p.column1) c`

// hydrateConcepts fills each ticket's Concepts from its cached plan.
func hydrateConcepts(project string, tickets []Ticket) error {
	rows, err := db.Query(`SELECT tickets.id, c.value FROM tickets, `+planConcepts+`
		WHERE tickets.project = ? AND c.type = 'text' ORDER BY tickets.created_at, tickets.id, p.column1, c.key`, project)
	if err != nil {
		return fmt.Errorf("loading plan concepts: %w", err)
	}
	defer rows.Close()
	declared := map[string][]string{}
	for rows.Next() {
		var id string
		var concept string
		if err := rows.Scan(&id, &concept); err != nil {
			return fmt.Errorf("loading plan concepts: %w", err)
		}
		declared[id] = append(declared[id], concept)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("loading plan concepts: %w", err)
	}
	for i := range tickets {
		tickets[i].Concepts = declared[tickets[i].ID]
	}
	return nil
}

// queryTickets runs a select over ticketColumns and collects the rows.
func queryTickets(query string, args ...any) ([]Ticket, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tickets := []Ticket{}
	for rows.Next() {
		ticket, err := scanTicket(rows.Scan)
		if err != nil {
			return nil, err
		}
		tickets = append(tickets, ticket)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := hydrateDependencies(tickets); err != nil {
		return nil, err
	}
	return tickets, nil
}

func hydrateDependencies(tickets []Ticket) error {
	for i := range tickets {
		dependsOn, blockedBy, err := dependenciesFor(tickets[i].ID)
		if err != nil {
			return err
		}
		tickets[i].DependsOnIDs = dependsOn
		tickets[i].BlockedByIDs = blockedBy
	}
	return nil
}

func dependenciesFor(id string) ([]string, []string, error) {
	rows, err := db.Query(`
		SELECT dep.id, dep.status
		FROM ticket_dependencies td
		JOIN tickets dep ON dep.id = td.depends_on_id
		WHERE td.ticket_id = ?
		ORDER BY dep.created_at ASC, dep.id ASC`, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var dependsOn []string
	var blockedBy []string
	for rows.Next() {
		var depID string
		var status string
		if err := rows.Scan(&depID, &status); err != nil {
			return nil, nil, err
		}
		dependsOn = append(dependsOn, depID)
		if status != "done" {
			blockedBy = append(blockedBy, depID)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return dependsOn, blockedBy, nil
}

// likeEscaper neutralizes the wildcards a search term may contain, so looking
// for "100%" or "order_rank" matches those characters instead of matching every
// ticket. The escape character itself has to go first.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// likePattern turns a search term into the substring pattern ListTickets
// compares against, paired with the ESCAPE clause in the query.
func likePattern(term string) string {
	return "%" + likeEscaper.Replace(term) + "%"
}

// StaleStatus is the status tickets get stuck in: an agent claims a ticket,
// crashes, and nothing moves it back. next skips it forever because it is no
// longer open, and nothing else mentions it again.
const StaleStatus = "in_progress"

// StaleAge is how long a ticket sits in that status before it is worth
// surfacing. A day is long enough that work in progress overnight is not
// flagged, and short enough that a crash is noticed the next morning. It is
// the CLI's default rather than this package's, so that asking for no
// threshold at all stays possible.
const StaleAge = 24 * time.Hour

type StaleOptions struct {
	Project string
	// Status is the status to consider stuck, defaulting to StaleStatus. Done
	// tickets never go stale, but open ones can, so the status is a knob.
	Status string
	// Older is how long since the last write a ticket must be. Zero means no
	// age filter, the way a zero Limit means no limit, so a caller that asks
	// for a threshold of nothing gets everything in the status instead of a
	// default it did not ask for.
	Older time.Duration
	Limit int
}

// StaleTickets returns the project's tickets that have sat in one status
// without a write for longer than options.Older, oldest first, so the ticket
// most likely abandoned is the one read first.
func StaleTickets(options StaleOptions) ([]Ticket, error) {
	project, err := ResolveProject(options.Project)
	if err != nil {
		return nil, err
	}
	if options.Limit < 0 {
		return nil, errors.New("limit must be >= 0")
	}
	status := options.Status
	if status == "" {
		status = StaleStatus
	}

	where := `project = ? AND status = ?`
	args := []any{project, status}
	if options.Older > 0 {
		// Timestamps are written by CURRENT_TIMESTAMP, which is UTC, so the
		// cutoff is formatted the same way. Both sides go through datetime() so
		// a value that reached the column in some other shape still compares
		// correctly.
		where += ` AND datetime(COALESCE(updated_at, created_at)) <= datetime(?)`
		args = append(args, time.Now().UTC().Add(-options.Older).Format(sqlTimeLayout))
	}
	query := `SELECT ` + ticketColumns + ` FROM tickets
			 WHERE ` + where + `
			 ORDER BY datetime(COALESCE(updated_at, created_at)) ASC, created_at ASC, id ASC`
	if options.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, options.Limit)
	}
	tickets, err := queryTickets(query, args...)
	if err != nil {
		return nil, err
	}
	leases, err := queryLeases(db, project)
	if err != nil {
		return nil, err
	}
	held := map[string][]string{}
	for _, lease := range leases {
		held[lease.TicketID] = append(held[lease.TicketID], lease.Concept)
	}
	for i := range tickets {
		tickets[i].Leases = held[tickets[i].ID]
	}
	return tickets, nil
}

// sqlTimeLayout is how SQLite's CURRENT_TIMESTAMP writes a time.
const sqlTimeLayout = "2006-01-02 15:04:05"

// FormatAge renders a duration the way a stale listing reads it: coarse, two
// units at most, because "3d4h idle" is the whole answer and the minutes are
// noise.
func FormatAge(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	}
	days := int(d.Hours()) / 24
	return fmt.Sprintf("%dd%dh", days, int(d.Hours())%24)
}

type sqlQueryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// leaseConflict matches when another in_progress ticket in the project leases
// a concept the outer tickets row's cached plan declares. A ticket reopened
// with its plan still cached would otherwise take its leases back on claim
// without the check tix plan makes.
const leaseConflict = `SELECT 1 FROM tickets holder,
		(VALUES ('$.concepts'), ('$.new_concepts')) hp, json_each(holder.plan, hp.column1) held,
		(VALUES ('$.concepts'), ('$.new_concepts')) wp, json_each(tickets.plan, wp.column1) wanted
	WHERE holder.project = tickets.project AND holder.status = 'in_progress' AND holder.id != tickets.id
		AND held.type = 'text' AND wanted.type = 'text' AND held.value = wanted.value`

// nextClaimable picks the next ticket to work on. A ticket with unfinished
// children is an epic: it is never claimed itself, and when it comes up next
// its own children are searched instead, in the same order. An epic with
// nothing claimable left is skipped. Top-level candidates are tickets with no
// parent, or whose parent is done, so children of a closed epic are not lost.
func nextClaimable(q sqlQueryer, project string, parentID *string, depth int) (string, bool, error) {
	if depth > 1000 {
		return "", false, errors.New("parent chain is too deep to search")
	}
	scope := `(parent_id IS NULL OR parent_id IN (SELECT id FROM tickets WHERE status = 'done'))`
	args := []any{project}
	if parentID != nil {
		scope = `parent_id = ?`
		args = append(args, *parentID)
	}
	rows, err := q.Query(
		`SELECT id, status, EXISTS (
				SELECT 1 FROM tickets child WHERE child.parent_id = tickets.id AND child.status != 'done'
			 ) FROM tickets
			 WHERE status != 'done'
			 AND project = ?
			 AND `+scope+`
			 AND NOT EXISTS (
				SELECT 1
				FROM ticket_dependencies td
				JOIN tickets dep ON dep.id = td.depends_on_id
				WHERE td.ticket_id = tickets.id
					AND dep.status != 'done'
			 )
			 AND NOT EXISTS (`+leaseConflict+`)
			 ORDER BY priority ASC, order_rank ASC`,
		args...,
	)
	if err != nil {
		return "", false, err
	}
	type candidate struct {
		id     string
		status string
		epic   bool
	}
	// Collected before recursing, since a transaction's connection cannot
	// run the next level's query while these rows are still open.
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.status, &c.epic); err != nil {
			rows.Close()
			return "", false, err
		}
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", false, err
	}

	for _, c := range candidates {
		if !c.epic {
			if c.status == "open" {
				return c.id, true, nil
			}
			continue
		}
		id, ok, err := nextClaimable(q, project, &c.id, depth+1)
		if err != nil || ok {
			return id, ok, err
		}
	}
	return "", false, nil
}

func NextTicket(project string) (Ticket, error) {
	project, err := ResolveProject(project)
	if err != nil {
		return Ticket{}, err
	}

	id, ok, err := nextClaimable(db, project, nil, 0)
	if err != nil {
		return Ticket{}, err
	}
	if !ok {
		return Ticket{}, errors.New("no open tickets")
	}
	ticket, err := scanTicket(db.QueryRow(`SELECT `+ticketColumns+` FROM tickets WHERE id = ?`, id).Scan)
	if err != nil {
		return Ticket{}, err
	}
	dependsOn, blockedBy, err := dependenciesFor(ticket.ID)
	if err != nil {
		return Ticket{}, err
	}
	ticket.DependsOnIDs = dependsOn
	ticket.BlockedByIDs = blockedBy
	return ticket, nil
}

// DefaultMaxActive is the global cap on in_progress tickets when TIX_MAX_ACTIVE
// is unset: more parallel work than a human can review only grows a queue.
const DefaultMaxActive = 20

// AtCapacityError reports that claiming more work would outrun review.
// Waiting is the in_progress work the human should get to first.
type AtCapacityError struct {
	Scope   string
	Max     int
	Waiting []Ticket
}

func (e *AtCapacityError) Error() string {
	return fmt.Sprintf("%s has %d in-progress tickets (cap %d); review or finish one before claiming more",
		e.Scope, len(e.Waiting), e.Max)
}

// CheckCapacity returns an *AtCapacityError when project is at its own
// max_active cap or the database is at the global TIX_MAX_ACTIVE cap.
//
// ponytail: checked outside the claim transaction, so racing claims can go one
// over the cap; move it into the claim tx if a hard cap ever matters.
func CheckCapacity(project string) error {
	project, err := ResolveProject(project)
	if err != nil {
		return err
	}
	var projectMax int
	if err := db.QueryRow(`SELECT max_active FROM projects WHERE name = ?`, project).Scan(&projectMax); err != nil {
		return fmt.Errorf("reading project cap: %w", err)
	}
	if projectMax > 0 {
		if err := capacityAt(project, project, projectMax); err != nil {
			return err
		}
	}
	globalMax, err := globalMaxActive()
	if err != nil {
		return err
	}
	if globalMax > 0 {
		return capacityAt("all projects", "", globalMax)
	}
	return nil
}

func globalMaxActive() (int, error) {
	value := strings.TrimSpace(os.Getenv("TIX_MAX_ACTIVE"))
	if value == "" {
		return DefaultMaxActive, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("TIX_MAX_ACTIVE must be 0 (no cap) or a positive integer, got %q", value)
	}
	return n, nil
}

// capacityAt lists in_progress tickets in project ("" for every project) and
// reports them as waiting once there are max of them.
func capacityAt(scope, project string, max int) error {
	rows, err := db.Query(`SELECT `+ticketColumns+` FROM tickets
		WHERE status = 'in_progress' AND (? = '' OR project = ?) ORDER BY updated_at, created_at, id`, project, project)
	if err != nil {
		return fmt.Errorf("listing in-progress tickets: %w", err)
	}
	defer rows.Close()
	var waiting []Ticket
	for rows.Next() {
		ticket, err := scanTicket(rows.Scan)
		if err != nil {
			return fmt.Errorf("listing in-progress tickets: %w", err)
		}
		waiting = append(waiting, ticket)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("listing in-progress tickets: %w", err)
	}
	if len(waiting) >= max {
		return &AtCapacityError{Scope: scope, Max: max, Waiting: waiting}
	}
	return nil
}

// QueueItem is a ticket waiting on a human, and since when.
type QueueItem struct {
	Ticket
	Since time.Time `json:"since"`
}

// ReviewQueue lists unfinished tickets whose plan awaits review, oldest wait
// first, in project or every project when project is "". Since is the latest
// plan event, which is when the current review wait began.
func ReviewQueue(project string) ([]QueueItem, error) {
	if project != "" {
		resolved, err := ResolveProject(project)
		if err != nil {
			return nil, err
		}
		project = resolved
	}
	tickets, err := queryTickets(`SELECT `+ticketColumns+` FROM tickets
		WHERE status != 'done' AND json_extract(plan, '$.review.state') = ?
			AND (? = '' OR project = ?)`, ReviewAwaiting, project, project)
	if err != nil {
		return nil, fmt.Errorf("listing review queue: %w", err)
	}
	items := make([]QueueItem, 0, len(tickets))
	for _, ticket := range tickets {
		if ticket.Plan, err = planFor(ticket.ID); err != nil {
			return nil, err
		}
		item := QueueItem{Ticket: ticket}
		// ponytail: one query per queued ticket; fine while the queue is human-sized.
		err := db.QueryRow(`SELECT at FROM ticket_events WHERE ticket_id = ? AND event = 'plan'
			ORDER BY id DESC LIMIT 1`, ticket.ID).Scan(&item.Since)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("reading plan time for ticket %s: %w", ticket.ID, err)
		}
		if item.Since.IsZero() {
			item.Since = ticket.UpdatedAt
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Since.Before(items[j].Since) })
	return items, nil
}

func ClaimNext(project string) (Ticket, error) {
	ticket, _, err := ClaimNextEvaluated(context.Background(), project)
	return ticket, err
}

// ClaimNextEvaluated applies the optional Jev judgment layer immediately
// before the existing claim transition. The returned evaluation is nil when
// Jev is off, preserving both behavior and network isolation by default.
func ClaimNextEvaluated(ctx context.Context, project string) (Ticket, *JevEvaluation, error) {
	cfg, err := loadJevConfig()
	if err != nil {
		return Ticket{}, nil, err
	}
	if cfg.Mode == JevOff {
		ticket, err := claimNext(ctx, project)
		return ticket, nil, err
	}

	candidate, err := NextTicket(project)
	if err != nil {
		return Ticket{}, nil, err
	}
	ref, err := RefFor(candidate.Project, candidate.ID)
	if err != nil {
		return Ticket{}, nil, err
	}
	evaluation := evaluateJev(ctx, cfg, candidate, ref)
	status := "in_progress"
	if cfg.Mode == JevEnforce && evaluation.Err == nil && evaluation.PolicyDecision == "require_human_input" {
		status = "blocked"
	}
	ticket, err := transitionOpenTicket(ctx, candidate.ID, status)
	if err != nil {
		return Ticket{}, &evaluation, err
	}
	// Telemetry must not turn Jev into a claim-time failure. The schema is
	// migrated with the rest of tix, so this can fail only on a database error
	// that the next normal write will also expose.
	_ = recordJevEvaluation(ticket.ID, evaluation)
	return ticket, &evaluation, nil
}

// Claim moves one named ticket to in_progress. Status is checked before
// capacity so that a ticket that cannot be claimed anyway reports why, rather
// than sending the caller off to clear the review queue.
func Claim(id string) (Ticket, error) {
	return claim(id, false)
}

// ClaimOverCap is Claim without the active-work caps, for a ticket a human
// named.
func ClaimOverCap(id string) (Ticket, error) {
	return claim(id, true)
}

func claim(id string, overCap bool) (Ticket, error) {
	ticket, err := Show(id)
	if err != nil {
		return Ticket{}, err
	}
	if ticket.Status != "open" {
		return Ticket{}, fmt.Errorf("ticket %s is %s; only open tickets can be claimed", id, ticket.Status)
	}
	if !overCap {
		if err := CheckCapacity(ticket.Project); err != nil {
			return Ticket{}, err
		}
	}
	return transitionOpenTicket(context.Background(), id, "in_progress")
}

func claimNext(ctx context.Context, project string) (Ticket, error) {
	project, err := ResolveProject(project)
	if err != nil {
		return Ticket{}, err
	}
	// Read before the transaction so git never runs while it is open.
	base, err := projectHead(ctx, project)
	if err != nil {
		return Ticket{}, err
	}

	tx, err := db.Begin()
	if err != nil {
		return Ticket{}, err
	}
	defer tx.Rollback()

	id, ok, err := nextClaimable(tx, project, nil, 0)
	if err != nil {
		return Ticket{}, err
	}
	if !ok {
		return Ticket{}, errors.New("no open tickets")
	}

	res, err := tx.Exec(
		`UPDATE tickets SET status = 'in_progress', updated_at = CURRENT_TIMESTAMP
			 WHERE id = ? AND status = 'open'`, id)
	if err != nil {
		return Ticket{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return Ticket{}, errors.New("ticket already claimed")
	}
	if err := recordEvent(tx, id, "claim", claimEvent{Status: "in_progress", Base: base}); err != nil {
		return Ticket{}, err
	}

	ticket, err := scanTicket(tx.QueryRow(
		`SELECT `+ticketColumns+` FROM tickets WHERE id = ?`, id).Scan)
	if err != nil {
		return Ticket{}, err
	}

	if err := tx.Commit(); err != nil {
		return Ticket{}, err
	}
	dependsOn, blockedBy, err := dependenciesFor(ticket.ID)
	if err != nil {
		return Ticket{}, err
	}
	ticket.DependsOnIDs = dependsOn
	ticket.BlockedByIDs = blockedBy
	return ticket, nil
}

func transitionOpenTicket(ctx context.Context, id string, status string) (Ticket, error) {
	current, err := Show(id)
	if err != nil {
		return Ticket{}, err
	}
	base, err := projectHead(ctx, current.Project)
	if err != nil {
		return Ticket{}, err
	}
	tx, err := db.Begin()
	if err != nil {
		return Ticket{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE tickets SET status = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = 'open'`, status, id)
	if err != nil {
		return Ticket{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Ticket{}, errors.New("ticket already claimed")
	}
	if err := recordEvent(tx, id, "claim", claimEvent{Status: status, Base: base}); err != nil {
		return Ticket{}, err
	}
	ticket, err := scanTicket(tx.QueryRow(`SELECT `+ticketColumns+` FROM tickets WHERE id = ?`, id).Scan)
	if err != nil {
		return Ticket{}, err
	}
	if err := tx.Commit(); err != nil {
		return Ticket{}, err
	}
	dependsOn, blockedBy, err := dependenciesFor(ticket.ID)
	if err != nil {
		return Ticket{}, err
	}
	ticket.DependsOnIDs, ticket.BlockedByIDs = dependsOn, blockedBy
	return ticket, nil
}

func Show(id string) (Ticket, error) {
	ticket, err := scanTicket(db.QueryRow(
		`SELECT `+ticketColumns+` FROM tickets WHERE id = ?`, id).Scan)
	if err != nil {
		return Ticket{}, noSuchTicket(id)
	}
	dependsOn, blockedBy, err := dependenciesFor(ticket.ID)
	if err != nil {
		return Ticket{}, err
	}
	ticket.DependsOnIDs = dependsOn
	ticket.BlockedByIDs = blockedBy
	if ticket.Plan, err = planFor(ticket.ID); err != nil {
		return Ticket{}, err
	}
	return ticket, nil
}

func AllTickets() ([]Ticket, error) {
	return queryTickets(`SELECT ` + ticketColumns + ` FROM tickets ORDER BY project ASC, priority ASC, order_rank ASC`)
}

// TicketsByStatus reads every project's tickets whose status is in include and
// not in exclude. An empty include matches every status. The filter runs in
// SQL, so tickets that are filtered out are never read.
func TicketsByStatus(include, exclude []string) ([]Ticket, error) {
	var where []string
	var args []any
	for _, filter := range []struct {
		op       string
		statuses []string
	}{{"IN", include}, {"NOT IN", exclude}} {
		if len(filter.statuses) == 0 {
			continue
		}
		where = append(where, `status `+filter.op+` (`+strings.TrimSuffix(strings.Repeat("?,", len(filter.statuses)), ",")+`)`)
		for _, status := range filter.statuses {
			args = append(args, status)
		}
	}
	query := `SELECT ` + ticketColumns + ` FROM tickets`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	return queryTickets(query+` ORDER BY project ASC, priority ASC, order_rank ASC`, args...)
}

// Projects summarizes every project in the table, including one whose tickets
// are all gone or that was created before its first ticket.
func Projects() ([]ProjectSummary, error) {
	known, err := ListProjects()
	if err != nil {
		return nil, err
	}
	prefixes, err := Prefixes()
	if err != nil {
		return nil, err
	}

	projects := make([]ProjectSummary, 0, len(known))
	indexes := map[string]int{}
	for _, project := range known {
		indexes[project.Name] = len(projects)
		projects = append(projects, ProjectSummary{
			Project:      project.Name,
			Key:          prefixes[project.Name],
			RepoPath:     project.RepoPath,
			StatusCounts: map[string]int{},
		})
	}

	rows, err := db.Query(`SELECT project, status, COUNT(*) FROM tickets GROUP BY project, status ORDER BY project ASC, status ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var project, status string
		var count int
		if err := rows.Scan(&project, &status, &count); err != nil {
			return nil, err
		}
		index, ok := indexes[project]
		if !ok {
			// Tickets whose project predates the table and could not be
			// backfilled (an empty name) still have to be counted somewhere.
			index = len(projects)
			indexes[project] = index
			projects = append(projects, ProjectSummary{
				Project:      project,
				Key:          prefixes[project],
				StatusCounts: map[string]int{},
			})
		}
		projects[index].StatusCounts[status] = count
		projects[index].Total += count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return projects, nil
}

// FormatStatusCounts renders a summary's per-status tallies as "done=1 open=3".
// The order is sorted rather than map order, so two identical summaries render
// identically instead of looking like a change.
func FormatStatusCounts(counts map[string]int) string {
	statuses := make([]string, 0, len(counts))
	for status := range counts {
		statuses = append(statuses, status)
	}
	sort.Strings(statuses)

	parts := make([]string, 0, len(statuses))
	for _, status := range statuses {
		parts = append(parts, fmt.Sprintf("%s=%d", status, counts[status]))
	}
	return strings.Join(parts, " ")
}

type EditOptions struct {
	Title    *string
	Body     *string
	Status   *string
	Priority *int
	Project  *string
	// ParentID sets the ticket's parent when non-nil; ClearParent removes it
	// regardless of ParentID. Both unset leaves the parent untouched, the way
	// a nil field leaves any other column untouched.
	ParentID          *string
	ClearParent       bool
	DependsOnIDs      *[]string
	ClearDependencies bool
}

func Edit(id string, options EditOptions) (Ticket, error) {
	sets := []string{}
	args := []any{}

	if options.Title != nil {
		sets = append(sets, `title = ?`)
		args = append(args, *options.Title)
	}
	if options.Body != nil {
		sets = append(sets, `body = ?`)
		args = append(args, *options.Body)
	}
	if options.Status != nil {
		sets = append(sets, `status = ?`)
		args = append(args, *options.Status)
	}
	if options.Priority != nil {
		sets = append(sets, `priority = ?`)
		args = append(args, *options.Priority)
	}
	var newProject string
	if options.Project != nil {
		// Moving a ticket to a project nobody created would hide it just as
		// thoroughly as adding it there in the first place.
		project, err := ResolveProject(*options.Project)
		if err != nil {
			return Ticket{}, err
		}
		newProject = project
		sets = append(sets, `project = ?`)
		args = append(args, project)
	}
	if options.ClearParent {
		sets = append(sets, `parent_id = NULL`)
	} else if options.ParentID != nil {
		if *options.ParentID == id {
			return Ticket{}, errors.New("a ticket cannot be its own parent")
		}
		project := newProject
		if project == "" {
			current, err := Show(id)
			if err != nil {
				return Ticket{}, err
			}
			project = current.Project
		}
		// The cycle check runs before checkParent's depth check so a cycle gets
		// its own, more specific message.
		if cyclic, err := descendsFrom(*options.ParentID, id); err != nil {
			return Ticket{}, err
		} else if cyclic {
			return Ticket{}, fmt.Errorf("setting parent to %s would create a cycle", *options.ParentID)
		}
		if err := checkParent(*options.ParentID, project); err != nil {
			return Ticket{}, err
		}
		var children int
		if err := db.QueryRow(`SELECT COUNT(*) FROM tickets WHERE parent_id = ?`, id).Scan(&children); err != nil {
			return Ticket{}, fmt.Errorf("counting children of %s: %w", id, err)
		}
		if children > 0 {
			return Ticket{}, fmt.Errorf("ticket %s is an epic with %d children, and epics are one level deep: it cannot also be a child. Add the new tickets under %s as siblings instead", id, children, *options.ParentID)
		}
		sets = append(sets, `parent_id = ?`)
		args = append(args, *options.ParentID)
	}
	// claim is recorded when the edit starts work, so the gates have a base.
	var claim *claimEvent
	if options.Status != nil && (*options.Status == "done" || *options.Status == "in_progress") {
		current, err := Show(id)
		if err != nil {
			return Ticket{}, err
		}
		// Editing other fields of a done ticket may resend its status.
		if *options.Status == "done" && current.Status != "done" {
			return Ticket{}, fmt.Errorf("edit cannot set status done; run tix done %s, or tix close %s --no-change if nothing changed", id, id)
		}
		if *options.Status == "in_progress" && current.Status != "in_progress" {
			project := newProject
			if project == "" {
				project = current.Project
			}
			base, err := projectHead(context.Background(), project)
			if err != nil {
				return Ticket{}, err
			}
			claim = &claimEvent{Status: *options.Status, Base: base}
		}
	}
	dependencyEdit := options.DependsOnIDs != nil || options.ClearDependencies
	if len(sets) == 0 && !dependencyEdit {
		return Ticket{}, errors.New("no fields to update")
	}
	if dependencyEdit {
		if options.DependsOnIDs != nil && options.ClearDependencies {
			return Ticket{}, errors.New("use either dependencies or clear dependencies, not both")
		}
		current, err := Show(id)
		if err != nil {
			return Ticket{}, err
		}
		project := newProject
		if project == "" {
			project = current.Project
		}
		dependencies := []string{}
		if options.DependsOnIDs != nil {
			dependencies = *options.DependsOnIDs
		}
		if err := checkDependencies(id, project, dependencies); err != nil {
			return Ticket{}, err
		}
		if blocked, err := hasUnfinishedDependencies(dependencies); err != nil {
			return Ticket{}, err
		} else if blocked && options.Status == nil {
			sets = append(sets, `status = 'blocked'`)
		} else if !blocked && options.Status == nil && current.Status == "blocked" {
			sets = append(sets, `status = 'open'`)
		}
	}
	// Appended after the empty check so an edit that changes nothing does not
	// make the ticket look freshly worked on.
	sets = append(sets, `updated_at = CURRENT_TIMESTAMP`)

	tx, err := db.Begin()
	if err != nil {
		return Ticket{}, err
	}
	defer tx.Rollback()

	// With no plan bytes this hashes only the ticket's side of an approval, so
	// comparing before and after tells whether the edit touched it.
	before, err := approvalHash(tx, id, nil)
	if errors.Is(err, sql.ErrNoRows) {
		return Ticket{}, noSuchTicket(id)
	} else if err != nil {
		return Ticket{}, err
	}

	args = append(args, id)
	if len(sets) > 0 {
		query := `UPDATE tickets SET ` + strings.Join(sets, `, `) + ` WHERE id = ?`
		res, err := tx.Exec(query, args...)
		if err != nil {
			return Ticket{}, fmt.Errorf("update failed: %w", err)
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return Ticket{}, noSuchTicket(id)
		}
	}
	if dependencyEdit {
		dependencies := []string{}
		if options.DependsOnIDs != nil {
			dependencies = *options.DependsOnIDs
		}
		if err := replaceDependencies(tx, id, dependencies); err != nil {
			return Ticket{}, fmt.Errorf("update dependencies failed: %w", err)
		}
	}
	if claim != nil {
		if err := recordEvent(tx, id, "claim", claim); err != nil {
			return Ticket{}, fmt.Errorf("recording claim of %s: %w", id, err)
		}
	}
	after, err := approvalHash(tx, id, nil)
	if err != nil {
		return Ticket{}, err
	}
	if after != before {
		if err := revokeApproval(tx, id); err != nil {
			return Ticket{}, fmt.Errorf("revoking approval of %s: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Ticket{}, err
	}

	return Show(id)
}

func Remove(id string, project string) error {
	project, err := ResolveProject(project)
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Removing a ticket changes what the tickets linked to it were approved
	// with, so note their content before the links go.
	linked, err := queryStrings(tx, `SELECT ticket_id FROM ticket_dependencies WHERE depends_on_id = ?
		UNION SELECT id FROM tickets WHERE parent_id = ?`, id, id)
	if err != nil {
		return fmt.Errorf("finding tickets linked to %s: %w", id, err)
	}
	before := map[string]string{}
	for _, other := range linked {
		if before[other], err = approvalHash(tx, other, nil); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(`DELETE FROM ticket_dependencies WHERE ticket_id = ? OR depends_on_id = ?`, id, id); err != nil {
		return fmt.Errorf("delete dependencies failed: %w", err)
	}
	res, err := tx.Exec(`DELETE FROM tickets WHERE id = ? AND project = ?`, id, project)
	if err != nil {
		return errors.New("delete failed")
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return noSuchTicket(id)
	}
	for _, other := range linked {
		after, err := approvalHash(tx, other, nil)
		if err != nil {
			return err
		}
		if after != before[other] {
			if err := revokeApproval(tx, other); err != nil {
				return fmt.Errorf("revoking approval of %s: %w", other, err)
			}
		}
	}
	return tx.Commit()
}
