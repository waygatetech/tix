package tix

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Event is one lifecycle transition from a ticket's append-only history.
type Event struct {
	Event string          `json:"event"`
	At    time.Time       `json:"at"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// recordEvent appends a lifecycle event. Callers pass their transaction so the
// event commits or rolls back with the transition it describes.
func recordEvent(exec sqlExecer, id string, event string, data any) error {
	var encoded any
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return fmt.Errorf("encoding %s event: %w", event, err)
		}
		encoded = string(b)
	}
	if _, err := exec.Exec(`INSERT INTO ticket_events (ticket_id, event, data) VALUES (?, ?, ?)`, id, event, encoded); err != nil {
		return fmt.Errorf("recording %s event: %w", event, err)
	}
	return nil
}

// Note appends a free-form handoff note to a ticket's history. It changes
// nothing else: a note records context, not a transition.
func Note(id string, body string) error {
	if strings.TrimSpace(body) == "" {
		return errors.New("a note body is required")
	}
	if _, err := Show(id); err != nil {
		return err
	}
	return recordEvent(db, id, "note", map[string]string{"body": body})
}

// NoteEntry is one handoff note, decoded from its event.
type NoteEntry struct {
	At   time.Time `json:"at"`
	Body string    `json:"body"`
}

// Notes returns a ticket's notes, oldest first.
func Notes(id string) ([]NoteEntry, error) {
	events, err := Events(id)
	if err != nil {
		return nil, err
	}
	notes := []NoteEntry{}
	for _, e := range events {
		if e.Event != "note" {
			continue
		}
		var data struct {
			Body string `json:"body"`
		}
		if err := json.Unmarshal(e.Data, &data); err != nil {
			return nil, fmt.Errorf("decoding note: %w", err)
		}
		notes = append(notes, NoteEntry{At: e.At, Body: data.Body})
	}
	return notes, nil
}

// EventKinds lists every event kind tix records, for validating --kind.
func EventKinds() []string {
	return []string{"claim", "plan", "approve", "done_attempt", "done", "override", "reject", "reopen", "reverted", "note"}
}

// EventsQuery filters events across tickets. Empty Project or Kinds match all.
type EventsQuery struct {
	Project string
	Kinds   []string
	Since   time.Time
}

// EventRow is one event with the ticket facts a reader needs to place it.
type EventRow struct {
	Ticket  string    `json:"ticket"`
	Project string    `json:"project"`
	Kind    string    `json:"kind"`
	Reason  string    `json:"reason"`
	At      time.Time `json:"at"`
	Tier    string    `json:"tier"`
}

// ListEvents returns matching events across tickets, oldest first. Tier is the
// ticket's latest plan tier, or "none" if it never had a plan.
func ListEvents(q EventsQuery) ([]EventRow, error) {
	valid := EventKinds()
	for _, k := range q.Kinds {
		if !slices.Contains(valid, k) {
			return nil, fmt.Errorf("unknown --kind %q: valid kinds are %s", k, strings.Join(valid, ", "))
		}
	}
	project := q.Project
	if project != "" {
		resolved, err := ResolveProject(project)
		if err != nil {
			return nil, err
		}
		project = resolved
	}
	rows, err := db.Query(`SELECT e.ticket_id, COALESCE(t.project, ''), e.event, e.at, COALESCE(e.data, '')
		FROM ticket_events e LEFT JOIN tickets t ON t.id = e.ticket_id
		WHERE ? = '' OR t.project = ? ORDER BY e.id`, project, project)
	if err != nil {
		return nil, fmt.Errorf("loading events: %w", err)
	}
	defer rows.Close()

	type raw struct {
		row  EventRow
		data string
	}
	var all []raw
	tiers := map[string]string{}
	for rows.Next() {
		var r raw
		if err := rows.Scan(&r.row.Ticket, &r.row.Project, &r.row.Kind, &r.row.At, &r.data); err != nil {
			return nil, fmt.Errorf("scanning event: %w", err)
		}
		r.row.At = r.row.At.UTC()
		if r.row.Kind == "plan" {
			var review Review
			if json.Unmarshal([]byte(r.data), &review) == nil {
				tiers[r.row.Ticket] = strconv.Itoa(review.Tier)
			}
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("loading events: %w", err)
	}

	events := []EventRow{}
	for _, r := range all {
		if len(q.Kinds) > 0 && !slices.Contains(q.Kinds, r.row.Kind) {
			continue
		}
		if r.row.At.Before(q.Since) {
			continue
		}
		var data struct {
			Reason string `json:"reason"`
			Body   string `json:"body"`
		}
		if r.data != "" {
			// Event payloads differ by kind; one that is not an object has no reason.
			_ = json.Unmarshal([]byte(r.data), &data)
		}
		r.row.Reason = data.Reason
		if r.row.Reason == "" {
			r.row.Reason = data.Body
		}
		r.row.Tier = "none"
		if t, ok := tiers[r.row.Ticket]; ok {
			r.row.Tier = t
		}
		events = append(events, r.row)
	}
	return events, nil
}

// Events returns a ticket's history, oldest first.
func Events(id string) ([]Event, error) {
	rows, err := db.Query(`SELECT event, at, data FROM ticket_events WHERE ticket_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("loading events: %w", err)
	}
	defer rows.Close()
	events := []Event{}
	for rows.Next() {
		var e Event
		var data sql.NullString
		if err := rows.Scan(&e.Event, &e.At, &data); err != nil {
			return nil, fmt.Errorf("scanning event: %w", err)
		}
		if data.Valid {
			e.Data = json.RawMessage(data.String)
		}
		events = append(events, e)
	}
	return events, rows.Err()
}
