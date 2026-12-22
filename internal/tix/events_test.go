package tix

import (
	"slices"
	"testing"
	"time"
)

func TestLifecycleEvents(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	epicID, err := Add("epic", "", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add(epic): %v", err)
	}
	epic := epicID
	childID, err := Add("child", "", 1, "acme", &epic)
	if err != nil {
		t.Fatalf("Add(child): %v", err)
	}
	child := childID

	if _, err := ClaimNext("acme"); err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if err := Done(child); err != nil {
		t.Fatalf("Done(%s): %v", child, err)
	}

	tests := []struct {
		name string
		id   string
		want []string
	}{
		{"child is claimed then done", child, []string{"claim", "done"}},
		{"epic closes with its last child", epic, []string{"done"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			events, err := Events(tt.id)
			if err != nil {
				t.Fatalf("Events(%s): %v", tt.id, err)
			}
			got := []string{}
			for _, e := range events {
				got = append(got, e.Event)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("events = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestListEvents(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	acme, err := Add("acme ticket", "", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add(acme): %v", err)
	}
	zen, err := Add("zen ticket", "", 1, "zen", nil)
	if err != nil {
		t.Fatalf("Add(zen): %v", err)
	}
	for _, id := range []string{acme, zen} {
		if err := Done(id); err != nil {
			t.Fatalf("Done(%s): %v", id, err)
		}
	}
	if err := Reject(acme, "missed a case"); err != nil {
		t.Fatalf("Reject: %v", err)
	}
	if err := Done(acme); err != nil {
		t.Fatalf("Done(acme) again: %v", err)
	}
	if err := Reopen(acme, "broke later"); err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	if err := Reject(zen, "zen reason"); err != nil {
		t.Fatalf("Reject(zen): %v", err)
	}

	past := time.Now().Add(-time.Hour)
	tests := []struct {
		name        string
		q           EventsQuery
		wantReasons []string
		wantErr     bool
	}{
		{"reject events in every project", EventsQuery{Kinds: []string{"reject"}, Since: past}, []string{"missed a case", "zen reason"}, false},
		{"reject events in one project", EventsQuery{Project: "acme", Kinds: []string{"reject"}, Since: past}, []string{"missed a case"}, false},
		{"several kinds", EventsQuery{Project: "acme", Kinds: []string{"reject", "reopen"}, Since: past}, []string{"missed a case", "broke later"}, false},
		{"window after every event", EventsQuery{Kinds: []string{"reject"}, Since: time.Now().Add(time.Hour)}, nil, false},
		{"unknown kind", EventsQuery{Kinds: []string{"rejct"}, Since: past}, nil, true},
		{"unknown project", EventsQuery{Project: "acmee", Since: past}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows, err := ListEvents(tt.q)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ListEvents error = %v, wantErr %v", err, tt.wantErr)
			}
			got := []string{}
			for _, r := range rows {
				got = append(got, r.Reason)
			}
			if len(tt.wantReasons) == 0 {
				tt.wantReasons = []string{}
			}
			if !slices.Equal(got, tt.wantReasons) {
				t.Errorf("reasons = %v, want %v", got, tt.wantReasons)
			}
		})
	}
}

func TestEventsAreAppendOnly(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	id, err := Add("ticket", "", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := Done(id); err != nil {
		t.Fatalf("Done: %v", err)
	}

	for _, stmt := range []string{
		`UPDATE ticket_events SET event = 'x'`,
		`DELETE FROM ticket_events`,
	} {
		t.Run(stmt, func(t *testing.T) {
			if _, err := db.Exec(stmt); err == nil {
				t.Errorf("%s succeeded, want append-only error", stmt)
			}
		})
	}

	if err := Remove(id, "acme"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	events, err := Events(id)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(events) != 1 {
		t.Errorf("after rm, events = %v, want the done event kept", events)
	}
}

func TestNote(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	id, err := Add("ticket", "", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}

	tests := []struct {
		name    string
		id      string
		body    string
		wantErr bool
	}{
		{"appends a note", id, "handoff: tests pass, docs next", false},
		{"rejects a blank note", id, "  \n", true},
		{"rejects a missing ticket", missingID, "lost", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Note(tt.id, tt.body)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Note(%s, %q) error = %v, wantErr %v", tt.id, tt.body, err, tt.wantErr)
			}
		})
	}

	notes, err := Notes(id)
	if err != nil {
		t.Fatalf("Notes: %v", err)
	}
	if len(notes) != 1 || notes[0].Body != "handoff: tests pass, docs next" {
		t.Errorf("notes = %+v, want the one appended note", notes)
	}
}
