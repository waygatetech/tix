package tix

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func setupTestDB(t *testing.T) {
	t.Helper()
	t.Setenv("TIX_JEV_MODE", "off")

	if db != nil {
		_ = db.Close()
	}

	t.Setenv("TIX_DB", t.TempDir()+"/tix.db")
	if err := InitDB(); err != nil {
		t.Fatalf("InitDB: %v", err)
	}

	t.Cleanup(func() {
		if db != nil {
			_ = db.Close()
			db = nil
		}
	})
}

// newProjects creates the projects a test's tickets belong to, which every
// ticket now needs: an unknown --project is an error, not a new project.
func newProjects(t *testing.T, names ...string) {
	t.Helper()

	for _, name := range names {
		if _, err := CreateProject(Project{Name: name}); err != nil {
			t.Fatalf("CreateProject(%q): %v", name, err)
		}
	}
}

// listLines renders a project's tickets the way the list command does, so tests
// that care about ordering and prefixes can assert on one line per ticket.
func listLines(t *testing.T, project string, showAll bool) []string {
	t.Helper()

	tickets, err := ListTickets(ListOptions{Project: project, ShowAll: showAll})
	if err != nil {
		t.Fatalf("ListTickets(%q, showAll=%v): %v", project, showAll, err)
	}
	prefixes, err := Prefixes()
	if err != nil {
		t.Fatalf("Prefixes(): %v", err)
	}

	var lines []string
	for _, ticket := range tickets {
		marker := ""
		if ticket.Status == "done" {
			marker = "x "
		}
		lines = append(lines, fmt.Sprintf("%s%s [P%d] %s",
			marker, FormatID(prefixes[ticket.Project], strconv.Itoa(ticketNumber(t, ticket.ID)), nil), ticket.Priority, ticket.Title))
	}
	return lines
}

// missingID is a well-formed ticket id no test database holds.
const missingID = "00000000-0000-4000-8000-000000000000"

// ticketNumber is a ticket's SQLite rowid, which counts up as tickets are
// added, so tests can name tickets 1, 2, 3 the way they did when ids were a
// counter.
func ticketNumber(t *testing.T, id string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT rowid FROM tickets WHERE id = ?`, id).Scan(&n); err != nil {
		t.Fatalf("rowid of %s: %v", id, err)
	}
	return n
}

// nthTicket is the id of the ticket whose ticketNumber is n.
func nthTicket(t *testing.T, n int) string {
	t.Helper()
	var id string
	if err := db.QueryRow(`SELECT id FROM tickets WHERE rowid = ?`, n).Scan(&id); err != nil {
		t.Fatalf("ticket %d: %v", n, err)
	}
	return id
}

// stripTimestamps checks that a read populated the timestamps and then clears
// them, so a test can compare the rest against a literal it can actually
// predict.
func stripTimestamps(t *testing.T, tickets []Ticket) []Ticket {
	t.Helper()

	stripped := make([]Ticket, len(tickets))
	for i, ticket := range tickets {
		if ticket.CreatedAt.IsZero() || ticket.UpdatedAt.IsZero() {
			t.Errorf("ticket %s timestamps = (%v, %v), want both set", ticket.ID, ticket.CreatedAt, ticket.UpdatedAt)
		}
		ticket.CreatedAt = time.Time{}
		ticket.UpdatedAt = time.Time{}
		ticket.Order = 0
		stripped[i] = ticket
	}
	return stripped
}

// backdate moves a ticket's last write into the past, which is the only way to
// test staleness without a test that sleeps for a day.
func backdate(t *testing.T, id string, age time.Duration) {
	t.Helper()

	when := time.Now().UTC().Add(-age).Format(sqlTimeLayout)
	if _, err := db.Exec(`UPDATE tickets SET updated_at = ? WHERE id = ?`, when, id); err != nil {
		t.Fatalf("backdate ticket %s: %v", id, err)
	}
}

func TestDBPathUsesTIXDBOverride(t *testing.T) {
	t.Setenv("TIX_DB", "/tmp/custom-tix.db")

	if got := dbPath(); got != "/tmp/custom-tix.db" {
		t.Fatalf("dbPath() = %q, want %q", got, "/tmp/custom-tix.db")
	}
}

func TestAddListNextAndProjectIsolation(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	firstID, err := Add("fix login bug", "users cannot log in", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add first ticket: %v", err)
	}
	secondID, err := Add("write docs", "README", 0, "acme", nil)
	if err != nil {
		t.Fatalf("Add second ticket: %v", err)
	}
	otherID, err := Add("refactor parser", "split tokens", 2, "zen", nil)
	if err != nil {
		t.Fatalf("Add other project ticket: %v", err)
	}

	for _, id := range []string{firstID, secondID, otherID} {
		if !uuidV4.MatchString(id) {
			t.Fatalf("Add id = %q, want a UUIDv4", id)
		}
	}

	got := listLines(t, "acme", false)
	want := []string{
		"ac-2 [P0] write docs",
		"ac-1 [P2] fix login bug",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listLines(acme, false) = %#v, want %#v", got, want)
	}

	next, err := NextTicket("acme")
	if err != nil {
		t.Fatalf("NextTicket(acme): %v", err)
	}
	if next.ID != secondID || next.Title != "write docs" || next.Body != "README" || next.Priority != 0 {
		t.Fatalf("NextTicket(acme) = (%s, %q, %q, %d), want (2, %q, %q, 0)",
			next.ID, next.Title, next.Body, next.Priority, "write docs", "README")
	}

	got = listLines(t, "zen", false)
	want = []string{"ze-3 [P2] refactor parser"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listLines(zen, false) = %#v, want %#v", got, want)
	}
}

func TestAddChecksPriorityRange(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	for _, tc := range []struct {
		priority int
		wantErr  bool
	}{
		{-1, true},
		{0, false},
		{5, false},
		{6, true},
	} {
		t.Run(fmt.Sprint(tc.priority), func(t *testing.T) {
			_, err := Add("t", "b", tc.priority, "acme", nil)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Add priority %d err = %v, want error %v", tc.priority, err, tc.wantErr)
			}
		})
	}
	tickets, err := AllTickets()
	if err != nil {
		t.Fatalf("AllTickets: %v", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("got %d tickets, want only the 2 in-range adds written", len(tickets))
	}
}

func TestNewTicketWritesNothing(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	depID, err := Add("dep", "b", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add dep: %v", err)
	}
	ticket, err := NewTicket("t", "b", 1, "acme", nil, depID)
	if err != nil {
		t.Fatalf("NewTicket: %v", err)
	}
	if ticket.ID != "" || ticket.Status != "blocked" || ticket.Priority != 1 {
		t.Fatalf("NewTicket = %+v, want no id, blocked, P1", ticket)
	}
	tickets, err := AllTickets()
	if err != nil {
		t.Fatalf("AllTickets: %v", err)
	}
	if len(tickets) != 1 {
		t.Fatalf("got %d tickets, want NewTicket to write none", len(tickets))
	}
}

func TestReadsNullUpdatedAtAsCreatedAt(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	id, err := Add("legacy ticket", "", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := db.Exec(`UPDATE tickets SET updated_at = NULL WHERE id = ?`, id); err != nil {
		t.Fatalf("clear updated_at: %v", err)
	}

	ticket, err := Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if !ticket.UpdatedAt.Equal(ticket.CreatedAt) {
		t.Errorf("updated_at = %v, want created_at %v", ticket.UpdatedAt, ticket.CreatedAt)
	}

	stale, err := StaleTickets(StaleOptions{Project: "acme", Status: "open"})
	if err != nil {
		t.Fatalf("StaleTickets: %v", err)
	}
	if len(stale) != 1 || stale[0].ID != id {
		t.Errorf("StaleTickets = %#v, want ticket %s", stale, id)
	}
}

func TestDoneFiltersOpenListAndNext(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	firstID, err := Add("first", "body one", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add first ticket: %v", err)
	}
	secondID, err := Add("second", "body two", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add second ticket: %v", err)
	}

	if err := Done(firstID); err != nil {
		t.Fatalf("Done(%s): %v", firstID, err)
	}

	got := listLines(t, "acme", false)
	want := []string{"ac-2 [P2] second"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listLines(acme, false) after Done = %#v, want %#v", got, want)
	}

	got = listLines(t, "acme", true)
	want = []string{"x ac-1 [P1] first", "ac-2 [P2] second"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listLines(acme, true) after Done = %#v, want %#v", got, want)
	}

	next, err := NextTicket("acme")
	if err != nil {
		t.Fatalf("NextTicket(acme): %v", err)
	}
	if next.ID != secondID || next.Title != "second" {
		t.Fatalf("NextTicket(acme) = (%s, %q, ...), want (%s, %q, ...)", next.ID, next.Title, secondID, "second")
	}

	if err := Done(secondID); err != nil {
		t.Fatalf("Done(%s): %v", secondID, err)
	}
	_, err = NextTicket("acme")
	if err == nil || err.Error() != "no open tickets" {
		t.Fatalf("NextTicket(acme) after all done error = %v, want no open tickets", err)
	}
}

func TestClaimNextDescendsIntoEpicAndDoneClosesIt(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	add := func(title string, priority int, parent *string) string {
		t.Helper()
		id, err := Add(title, "", priority, "acme", parent)
		if err != nil {
			t.Fatalf("Add(%q): %v", title, err)
		}
		return id
	}
	epic := add("epic", 1, nil)
	loose := add("loose", 2, nil)
	child1 := add("child one", 3, &epic)
	child2 := add("child two", 3, &epic)

	// The epic outranks the loose ticket, so its lower-priority children do too.
	for _, want := range []string{child1, child2, loose} {
		got, err := ClaimNext("acme")
		if err != nil {
			t.Fatalf("ClaimNext: %v", err)
		}
		if got.ID != want {
			t.Fatalf("ClaimNext = %s (%s), want %s", got.ID, got.Title, want)
		}
	}
	if _, err := ClaimNext("acme"); err == nil || err.Error() != "no open tickets" {
		t.Fatalf("ClaimNext with only the epic left = %v, want no open tickets", err)
	}

	if err := Done(child1); err != nil {
		t.Fatalf("Done(child1): %v", err)
	}
	if ticket, _ := Show(epic); ticket.Status != "open" {
		t.Fatalf("epic status after one child done = %q, want open", ticket.Status)
	}
	if err := Done(child2); err != nil {
		t.Fatalf("Done(child2): %v", err)
	}
	if ticket, _ := Show(epic); ticket.Status != "done" {
		t.Fatalf("epic status after all children done = %q, want done", ticket.Status)
	}
}

func TestListTicketsFilters(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	firstID, err := Add("first", "body", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add first ticket: %v", err)
	}
	if _, err := Add("second", "body", 2, "acme", nil); err != nil {
		t.Fatalf("Add second ticket: %v", err)
	}
	if _, err := Add("third", "body", 1, "acme", nil); err != nil {
		t.Fatalf("Add third ticket: %v", err)
	}
	if _, err := Add("other project", "body", 1, "zen", nil); err != nil {
		t.Fatalf("Add other project ticket: %v", err)
	}
	if err := Done(firstID); err != nil {
		t.Fatalf("Done(%s): %v", firstID, err)
	}

	priority := 1
	got, err := ListTickets(ListOptions{
		Project:  "acme",
		Status:   "open",
		Priority: &priority,
		Limit:    1,
	})
	if err != nil {
		t.Fatalf("ListTickets filtered: %v", err)
	}
	want := []Ticket{
		{
			ID:       nthTicket(t, 3),
			Title:    "third",
			Body:     "body",
			Status:   "open",
			Priority: 1,
			Project:  "acme",
		},
	}
	if got := stripTimestamps(t, got); !reflect.DeepEqual(got, want) {
		t.Fatalf("ListTickets filtered = %#v, want %#v", got, want)
	}
}

// TestListTicketsQueryMatchesTitleAndBody covers the search filter: what it
// looks in, what it ignores, and that it composes with the other filters rather
// than replacing them.
func TestListTicketsQueryMatchesTitleAndBody(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	for _, ticket := range []struct {
		title, body string
		project     string
	}{
		{"fix search timeout", "the query never returns", "acme"},
		{"add tests", "cover the SEARCH path", "acme"},
		{"unrelated", "nothing to see", "acme"},
		{"search elsewhere", "another backlog", "zen"},
	} {
		if _, err := Add(ticket.title, ticket.body, 2, ticket.project, nil); err != nil {
			t.Fatalf("Add(%q): %v", ticket.title, err)
		}
	}

	for _, tc := range []struct {
		name    string
		options ListOptions
		want    []string
	}{
		{
			name:    "matches title and body, ignoring case",
			options: ListOptions{Project: "acme", Query: "search"},
			want:    []string{"fix search timeout", "add tests"},
		},
		{
			name:    "stays inside the project",
			options: ListOptions{Project: "zen", Query: "search"},
			want:    []string{"search elsewhere"},
		},
		{
			name:    "composes with the other filters",
			options: ListOptions{Project: "acme", Query: "search", Limit: 1},
			want:    []string{"fix search timeout"},
		},
		{
			name:    "an empty query filters nothing",
			options: ListOptions{Project: "acme", Query: "  "},
			want:    []string{"fix search timeout", "add tests", "unrelated"},
		},
		{
			// A wildcard is a character to look for, not a pattern: a query of
			// "%" that matched everything would be worse than useless for the
			// duplicate check this exists for.
			name:    "wildcards are matched literally",
			options: ListOptions{Project: "acme", Query: "%"},
			want:    nil,
		},
		{
			name:    "no match returns nothing",
			options: ListOptions{Project: "acme", Query: "deploy"},
			want:    nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tickets, err := ListTickets(tc.options)
			if err != nil {
				t.Fatalf("ListTickets: %v", err)
			}
			var got []string
			for _, ticket := range tickets {
				got = append(got, ticket.Title)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("titles = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// TestListTicketsQuerySeesDoneTickets keeps the status filter in charge of which
// statuses a search covers: a caller asking for every status gets the done
// ticket too, which is the one that says the work already happened.
func TestListTicketsQuerySeesDoneTickets(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	id, err := Add("fix search timeout", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := Done(id); err != nil {
		t.Fatalf("Done(%s): %v", id, err)
	}

	open, err := ListTickets(ListOptions{Project: "acme", Query: "search"})
	if err != nil {
		t.Fatalf("ListTickets: %v", err)
	}
	if len(open) != 0 {
		t.Errorf("default search = %#v, want the done ticket hidden", open)
	}

	all, err := ListTickets(ListOptions{Project: "acme", Query: "search", ShowAll: true})
	if err != nil {
		t.Fatalf("ListTickets showing all: %v", err)
	}
	if len(all) != 1 || all[0].ID != id {
		t.Errorf("search over all statuses = %#v, want ticket %s", all, id)
	}
}

func TestShowReturnsTicketByID(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	id, err := Add("show me", "full details", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add ticket: %v", err)
	}

	got, err := Show(id)
	if err != nil {
		t.Fatalf("Show(%s): %v", id, err)
	}
	want := Ticket{
		ID:       id,
		Title:    "show me",
		Body:     "full details",
		Status:   "open",
		Priority: 1,
		Project:  "acme",
	}
	if got := stripTimestamps(t, []Ticket{got})[0]; !reflect.DeepEqual(got, want) {
		t.Fatalf("Show(%s) = %#v, want %#v", id, got, want)
	}

	if _, err := Show(missingID); err == nil || !strings.Contains(err.Error(), "no such ticket: "+missingID) {
		t.Fatalf("Show missing ticket error = %v, want no such ticket: %s", err, missingID)
	}
	if _, err := Show(missingID); err == nil || !strings.Contains(err.Error(), dbPath()) {
		t.Fatalf("Show missing ticket error = %v, want it to name %s", err, dbPath())
	}
}

// The point of updated_at is that a write moves it: a ticket whose last write
// is old is one nothing has touched, which is what staleness means.
func TestWritesMoveUpdatedAt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(id string) error
	}{
		{"Done", func(id string) error { return Done(id) }},
		{"Bump", func(id string) error { _, _, err := Bump(id, 0); return err }},
		{"Edit", func(id string) error {
			title := "retitled"
			_, err := Edit(id, EditOptions{Title: &title})
			return err
		}},
		{"ClaimNext", func(string) error { _, err := ClaimNext("acme"); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A database per case, so ClaimNext cannot claim a ticket an
			// earlier case left lying around.
			setupTestDB(t)
			newProjects(t, "acme")

			id, err := Add(tc.name, "body", 2, "acme", nil)
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			backdate(t, id, 48*time.Hour)

			before, err := Show(id)
			if err != nil {
				t.Fatalf("Show before write: %v", err)
			}
			if err := tc.write(id); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}

			after, err := Show(id)
			if err != nil {
				t.Fatalf("Show after write: %v", err)
			}
			if !after.UpdatedAt.After(before.UpdatedAt) {
				t.Errorf("updated_at = %v after %s, want later than %v", after.UpdatedAt, tc.name, before.UpdatedAt)
			}
			// created_at is the one timestamp a write must not touch, or every
			// ticket looks as though it were filed the moment it was last edited.
			if !after.CreatedAt.Equal(before.CreatedAt) {
				t.Errorf("created_at = %v after %s, want %v", after.CreatedAt, tc.name, before.CreatedAt)
			}
		})
	}
}

func TestEditStoresStructuredBody(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	id, err := Add("avatar dropdown", "old body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}

	body := "## Problem\n\n" +
		"The avatar dropdown menu is implemented differently on admin dashboard pages and attendee-facing pages.\n\n" +
		"## Scope\n\n" +
		"Consolidate the avatar dropdown into one shared component used by `templates/layout.html` and `templates/admin/layout.html`.\n"
	ticket, err := Edit(id, EditOptions{Body: &body})
	if err != nil {
		t.Fatalf("Edit body: %v", err)
	}
	if ticket.Body != body {
		t.Fatalf("body = %q, want %q", ticket.Body, body)
	}

	shown, err := Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if shown.Body != body {
		t.Fatalf("stored body = %q, want %q", shown.Body, body)
	}
}

// An edit that sets no fields is rejected, and must not count as a write: a
// failed call should not make an abandoned ticket look freshly worked on.
func TestEmptyEditLeavesUpdatedAtAlone(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	id, err := Add("untouched", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	backdate(t, id, 48*time.Hour)
	before, err := Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}

	if _, err := Edit(id, EditOptions{}); err == nil {
		t.Fatal("Edit with no fields = nil, want an error")
	}

	after, err := Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("updated_at = %v after a rejected edit, want %v", after.UpdatedAt, before.UpdatedAt)
	}
}

func TestStaleTicketsFindsAbandonedClaims(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	for _, title := range []string{"abandoned", "very abandoned", "just claimed", "still open"} {
		if _, err := Add(title, "body", 2, "acme", nil); err != nil {
			t.Fatalf("Add(%q): %v", title, err)
		}
	}
	if _, err := Add("other backlog", "body", 2, "zen", nil); err != nil {
		t.Fatalf("Add(zen): %v", err)
	}

	inProgress := "in_progress"
	for n, age := range map[int]time.Duration{
		1: 30 * time.Hour,     // claimed and abandoned
		2: 7 * 24 * time.Hour, // abandoned longer ago
		3: 10 * time.Minute,   // claimed, still being worked on
	} {
		if _, err := Edit(nthTicket(t, n), EditOptions{Status: &inProgress}); err != nil {
			t.Fatalf("Edit(%d): %v", n, err)
		}
		backdate(t, nthTicket(t, n), age)
	}
	// An old ticket nobody claimed is a backlog, not a stuck ticket.
	backdate(t, nthTicket(t, 4), 30*24*time.Hour)
	if _, err := Edit(nthTicket(t, 5), EditOptions{Status: &inProgress}); err != nil {
		t.Fatalf("Edit(5): %v", err)
	}
	backdate(t, nthTicket(t, 5), 30*time.Hour)

	stale, err := StaleTickets(StaleOptions{Project: "acme", Older: StaleAge})
	if err != nil {
		t.Fatalf("StaleTickets: %v", err)
	}
	// Oldest first, so the ticket most likely abandoned is read first.
	if got := ticketIDs(t, stale); !reflect.DeepEqual(got, []int{2, 1}) {
		t.Fatalf("StaleTickets(acme) = %v, want [2 1]", got)
	}

	// The threshold is a knob: narrow it and the ticket claimed minutes ago
	// shows up too. Zero asks for no threshold at all, which is the same set
	// here rather than the default quietly coming back.
	for _, older := range []time.Duration{time.Minute, 0} {
		stale, err = StaleTickets(StaleOptions{Project: "acme", Older: older})
		if err != nil {
			t.Fatalf("StaleTickets(older=%v): %v", older, err)
		}
		if got := ticketIDs(t, stale); !reflect.DeepEqual(got, []int{2, 1, 3}) {
			t.Fatalf("StaleTickets(acme, %v) = %v, want [2 1 3]", older, got)
		}
	}

	// So is the status: an untouched open ticket is findable on request.
	stale, err = StaleTickets(StaleOptions{Project: "acme", Status: "open", Older: StaleAge})
	if err != nil {
		t.Fatalf("StaleTickets with a status: %v", err)
	}
	if got := ticketIDs(t, stale); !reflect.DeepEqual(got, []int{4}) {
		t.Fatalf("StaleTickets(acme, open) = %v, want [4]", got)
	}

	stale, err = StaleTickets(StaleOptions{Project: "acme", Older: StaleAge, Limit: 1})
	if err != nil {
		t.Fatalf("StaleTickets with a limit: %v", err)
	}
	if got := ticketIDs(t, stale); !reflect.DeepEqual(got, []int{2}) {
		t.Fatalf("StaleTickets(acme, limit 1) = %v, want [2]", got)
	}

	if _, err := StaleTickets(StaleOptions{Project: "acme", Limit: -1}); err == nil {
		t.Error("StaleTickets with a negative limit = nil, want an error")
	}
	if _, err := StaleTickets(StaleOptions{Project: "nope"}); err == nil {
		t.Error("StaleTickets on an unknown project = nil, want an error")
	}
}

// ticketIDs lists tickets by ticketNumber.
func ticketIDs(t *testing.T, tickets []Ticket) []int {
	t.Helper()
	ids := make([]int, len(tickets))
	for i, ticket := range tickets {
		ids[i] = ticketNumber(t, ticket.ID)
	}
	return ids
}

func TestFormatAge(t *testing.T) {
	for _, tc := range []struct {
		age  time.Duration
		want string
	}{
		{-time.Hour, "<1m"},
		{30 * time.Second, "<1m"},
		{90 * time.Second, "1m"},
		{59 * time.Minute, "59m"},
		{time.Hour + 30*time.Minute, "1h30m"},
		{25 * time.Hour, "1d1h"},
		{7 * 24 * time.Hour, "7d0h"},
	} {
		if got := FormatAge(tc.age); got != tc.want {
			t.Errorf("FormatAge(%v) = %q, want %q", tc.age, got, tc.want)
		}
	}
}

func TestClaimNextMarksTicketInProgress(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	if _, err := Add("first", "body", 2, "acme", nil); err != nil {
		t.Fatalf("Add first ticket: %v", err)
	}
	if _, err := Add("second", "body", 0, "acme", nil); err != nil {
		t.Fatalf("Add second ticket: %v", err)
	}

	ticket, err := ClaimNext("acme")
	if err != nil {
		t.Fatalf("ClaimNext(acme): %v", err)
	}
	if ticket.ID != nthTicket(t, 2) || ticket.Status != "in_progress" {
		t.Fatalf("ClaimNext(acme) = %#v, want ticket 2 in_progress", ticket)
	}

	if _, err := NextTicket("acme"); err != nil {
		t.Fatalf("NextTicket(acme) after claim should find remaining open ticket: %v", err)
	}

	claimed, err := Show(nthTicket(t, 2))
	if err != nil {
		t.Fatalf("Show(2): %v", err)
	}
	if claimed.Status != "in_progress" {
		t.Fatalf("claimed ticket status = %q, want in_progress", claimed.Status)
	}
}

func TestDependenciesBlockQueueAndUnblockWhenDone(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	aID, err := Add("A", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add(A): %v", err)
	}
	a := aID
	bID, err := Add("B", "body", 0, "acme", nil, a)
	if err != nil {
		t.Fatalf("Add(B): %v", err)
	}
	cID, err := Add("C", "body", 1, "acme", nil, a)
	if err != nil {
		t.Fatalf("Add(C): %v", err)
	}
	c := cID
	dID, err := Add("D", "body", 0, "acme", nil, c)
	if err != nil {
		t.Fatalf("Add(D): %v", err)
	}

	for _, id := range []string{bID, cID, dID} {
		ticket, err := Show(id)
		if err != nil {
			t.Fatalf("Show(%s): %v", id, err)
		}
		if ticket.Status != "blocked" {
			t.Fatalf("ticket %s status = %q, want blocked", id, ticket.Status)
		}
		if len(ticket.BlockedByIDs) != 1 {
			t.Fatalf("ticket %s blocked_by = %v, want one blocker", id, ticket.BlockedByIDs)
		}
	}

	next, err := NextTicket("acme")
	if err != nil {
		t.Fatalf("NextTicket(acme): %v", err)
	}
	if next.ID != a {
		t.Fatalf("NextTicket(acme) = %s, want A (%s)", next.ID, a)
	}

	if err := Done(a); err != nil {
		t.Fatalf("Done(A): %v", err)
	}

	b, err := Show(bID)
	if err != nil {
		t.Fatalf("Show(B): %v", err)
	}
	if b.Status != "open" || len(b.BlockedByIDs) != 0 {
		t.Fatalf("B after Done(A) = status %q blocked_by %v, want open and unblocked", b.Status, b.BlockedByIDs)
	}
	cTicket, err := Show(c)
	if err != nil {
		t.Fatalf("Show(C): %v", err)
	}
	if cTicket.Status != "open" || len(cTicket.BlockedByIDs) != 0 {
		t.Fatalf("C after Done(A) = status %q blocked_by %v, want open and unblocked", cTicket.Status, cTicket.BlockedByIDs)
	}
	d, err := Show(dID)
	if err != nil {
		t.Fatalf("Show(D): %v", err)
	}
	if d.Status != "blocked" || !reflect.DeepEqual(d.BlockedByIDs, []string{c}) {
		t.Fatalf("D after Done(A) = status %q blocked_by %v, want blocked by C", d.Status, d.BlockedByIDs)
	}
}

func TestOpenTicketWithUnfinishedDependencyIsSkipped(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	blockerID, err := Add("blocker", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add(blocker): %v", err)
	}
	blocker := blockerID
	if _, err := Add("blocked", "body", 0, "acme", nil, blocker); err != nil {
		t.Fatalf("Add(blocked): %v", err)
	}
	open := "open"
	if _, err := Edit(nthTicket(t, 2), EditOptions{Status: &open}); err != nil {
		t.Fatalf("Edit(blocked open): %v", err)
	}

	next, err := ClaimNext("acme")
	if err != nil {
		t.Fatalf("ClaimNext(acme): %v", err)
	}
	if next.ID != blocker {
		t.Fatalf("ClaimNext(acme) = %s, want blocker %s", next.ID, blocker)
	}
}

func TestEditSetsClearsAndRejectsDependencyCycles(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	firstID, err := Add("first", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add(first): %v", err)
	}
	secondID, err := Add("second", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add(second): %v", err)
	}
	otherID, err := Add("other", "body", 2, "zen", nil)
	if err != nil {
		t.Fatalf("Add(other): %v", err)
	}

	first := firstID
	deps := []string{first}
	second, err := Edit(secondID, EditOptions{DependsOnIDs: &deps})
	if err != nil {
		t.Fatalf("Edit(set dependencies): %v", err)
	}
	if second.Status != "blocked" || !reflect.DeepEqual(second.DependsOnIDs, []string{first}) {
		t.Fatalf("second after dependency edit = %#v, want blocked depending on first", second)
	}

	if _, err := Edit(first, EditOptions{DependsOnIDs: &[]string{secondID}}); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("Edit(cyclic dependency) error = %v, want cycle", err)
	}
	if _, err := Edit(secondID, EditOptions{DependsOnIDs: &[]string{otherID}}); err == nil || !strings.Contains(err.Error(), "belongs to project") {
		t.Fatalf("Edit(cross-project dependency) error = %v, want project mismatch", err)
	}

	second, err = Edit(secondID, EditOptions{ClearDependencies: true})
	if err != nil {
		t.Fatalf("Edit(clear dependencies): %v", err)
	}
	if second.Status != "open" || len(second.DependsOnIDs) != 0 || len(second.BlockedByIDs) != 0 {
		t.Fatalf("second after clear = %#v, want open with no dependencies", second)
	}
}

func TestBumpChangesPriorityAndOrdering(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	firstID, err := Add("first", "body", 3, "acme", nil)
	if err != nil {
		t.Fatalf("Add first ticket: %v", err)
	}
	if _, err := Add("second", "body", 1, "acme", nil); err != nil {
		t.Fatalf("Add second ticket: %v", err)
	}

	id, priority, err := Bump(firstID, 0)
	if err != nil {
		t.Fatalf("Bump(%s, 0): %v", firstID, err)
	}
	if id != firstID || priority != 0 {
		t.Fatalf("Bump returned (%s, %d), want (%s, 0)", id, priority, firstID)
	}

	got := listLines(t, "acme", false)
	want := []string{"ac-1 [P0] first", "ac-2 [P1] second"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listLines(acme, false) after Bump = %#v, want %#v", got, want)
	}
}

func TestReorderChangesSequenceWithinPriority(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	firstID, err := Add("first", "body", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add first ticket: %v", err)
	}
	secondID, err := Add("second", "body", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add second ticket: %v", err)
	}
	thirdID, err := Add("third", "body", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add third ticket: %v", err)
	}

	if err := Reorder([]string{thirdID, firstID, secondID}); err != nil {
		t.Fatalf("Reorder: %v", err)
	}

	got := listLines(t, "acme", false)
	want := []string{"ac-3 [P1] third", "ac-1 [P1] first", "ac-2 [P1] second"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listLines(acme, false) after Reorder = %#v, want %#v", got, want)
	}
	ticket, err := Show(thirdID)
	if err != nil {
		t.Fatalf("Show reordered ticket: %v", err)
	}
	if ticket.Order == 0 {
		t.Fatalf("Order = 0 after Reorder, want internal order populated")
	}

	if err := Reorder([]string{missingID}); err == nil {
		t.Fatal("Reorder with unknown id: want error, got nil")
	}
}

func TestReorderRejectsDuplicatesWithoutChangingSequence(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	firstID, err := Add("first", "body", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add first ticket: %v", err)
	}
	secondID, err := Add("second", "body", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add second ticket: %v", err)
	}

	err = Reorder([]string{secondID, firstID, firstID})
	if err == nil || !strings.Contains(err.Error(), "duplicate ticket") {
		t.Fatalf("Reorder duplicate error = %v, want duplicate ticket", err)
	}

	got := listLines(t, "acme", false)
	want := []string{"ac-1 [P1] first", "ac-2 [P1] second"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listLines(acme, false) after duplicate Reorder = %#v, want %#v", got, want)
	}
}

func TestReorderRejectsMissingTicketWithoutChangingSequence(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	firstID, err := Add("first", "body", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add first ticket: %v", err)
	}
	secondID, err := Add("second", "body", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add second ticket: %v", err)
	}

	err = Reorder([]string{secondID, missingID, firstID})
	if err == nil || !strings.Contains(err.Error(), "no such ticket: "+missingID) {
		t.Fatalf("Reorder missing error = %v, want no such ticket", err)
	}

	got := listLines(t, "acme", false)
	want := []string{"ac-1 [P1] first", "ac-2 [P1] second"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listLines(acme, false) after missing Reorder = %#v, want %#v", got, want)
	}
}

func TestProjectsListsStatusCounts(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	firstID, err := Add("first acme", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add acme ticket: %v", err)
	}
	if _, err := Add("zen", "body", 2, "zen", nil); err != nil {
		t.Fatalf("Add zen ticket: %v", err)
	}
	if _, err := Add("second acme", "body", 2, "acme", nil); err != nil {
		t.Fatalf("Add second acme ticket: %v", err)
	}
	if err := Done(firstID); err != nil {
		t.Fatalf("Done(%s): %v", firstID, err)
	}

	got, err := Projects()
	if err != nil {
		t.Fatalf("Projects(): %v", err)
	}
	want := []ProjectSummary{
		{
			Project: "acme",
			Key:     "ac",
			StatusCounts: map[string]int{
				"done": 1,
				"open": 1,
			},
			Total: 2,
		},
		{
			Project: "zen",
			Key:     "ze",
			StatusCounts: map[string]int{
				"open": 1,
			},
			Total: 1,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Projects() = %#v, want %#v", got, want)
	}
}

func TestRemoveDeletesOnlyWithinProject(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	acmeID, err := Add("shared", "acme body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add acme ticket: %v", err)
	}
	if _, err := Add("shared", "zen body", 2, "zen", nil); err != nil {
		t.Fatalf("Add zen ticket: %v", err)
	}

	if err := Remove(acmeID, "zen"); err == nil || !strings.Contains(err.Error(), "no such ticket") {
		t.Fatalf("Remove(%s, zen) error = %v, want no such ticket", acmeID, err)
	}
	if err := Remove(acmeID, "acme"); err != nil {
		t.Fatalf("Remove(%s, acme): %v", acmeID, err)
	}

	if got := listLines(t, "acme", true); len(got) != 0 {
		t.Fatalf("listLines(acme, true) after Remove = %#v, want empty", got)
	}

	got := listLines(t, "zen", true)
	want := []string{"ze-2 [P2] shared"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listLines(zen, true) after Remove = %#v, want %#v", got, want)
	}
}

func TestAddWithParentGroupsUnderEpic(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	epicID, err := Add("epic", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add(epic): %v", err)
	}
	epic := epicID
	childID, err := Add("child", "body", 2, "acme", &epic)
	if err != nil {
		t.Fatalf("Add(child): %v", err)
	}

	child, err := Show(childID)
	if err != nil {
		t.Fatalf("Show(child): %v", err)
	}
	if child.ParentID == nil || *child.ParentID != epic {
		t.Fatalf("child.ParentID = %v, want %s", child.ParentID, epic)
	}

	children, err := ListTickets(ListOptions{Project: "acme", ShowAll: true, ParentID: &epic})
	if err != nil {
		t.Fatalf("ListTickets(ParentID): %v", err)
	}
	if len(children) != 1 || children[0].ID != childID {
		t.Fatalf("ListTickets(ParentID) = %#v, want just the child", children)
	}
}

func TestAddRejectsAParentFromAnotherProject(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	epicID, err := Add("epic", "body", 2, "zen", nil)
	if err != nil {
		t.Fatalf("Add(epic): %v", err)
	}
	epic := epicID
	if _, err := Add("child", "body", 2, "acme", &epic); err == nil || !strings.Contains(err.Error(), "belongs to project") {
		t.Fatalf("Add(child) error = %v, want a cross-project parent error", err)
	}
}

func TestAddSplitRecordsTheOrigin(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	origin, err := Add("big", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add(origin): %v", err)
	}
	foreign, err := Add("elsewhere", "body", 2, "zen", nil)
	if err != nil {
		t.Fatalf("Add(foreign): %v", err)
	}

	t.Run("records the origin", func(t *testing.T) {
		id, err := AddSplit("piece", "body", 2, "acme", nil, &origin)
		if err != nil {
			t.Fatalf("AddSplit: %v", err)
		}
		piece, err := Show(id)
		if err != nil {
			t.Fatalf("Show: %v", err)
		}
		if piece.SplitFromID == nil || *piece.SplitFromID != origin {
			t.Fatalf("SplitFromID = %v, want %s", piece.SplitFromID, origin)
		}
	})

	t.Run("plain add leaves it unset", func(t *testing.T) {
		id, err := Add("plain", "body", 2, "acme", nil)
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		plain, err := Show(id)
		if err != nil {
			t.Fatalf("Show: %v", err)
		}
		if plain.SplitFromID != nil {
			t.Fatalf("SplitFromID = %q, want nil", *plain.SplitFromID)
		}
	})

	var before int
	if err := db.QueryRow(`SELECT COUNT(*) FROM tickets`).Scan(&before); err != nil {
		t.Fatalf("count tickets: %v", err)
	}
	missing := "no-such-id"
	rejects := []struct {
		name      string
		splitFrom *string
		want      string
	}{
		{"another project", &foreign, "belongs to project"},
		{"unknown id", &missing, "no such ticket"},
	}
	for _, tt := range rejects {
		t.Run("rejects "+tt.name, func(t *testing.T) {
			if _, err := AddSplit("piece", "body", 2, "acme", nil, tt.splitFrom); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("AddSplit error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
	var after int
	if err := db.QueryRow(`SELECT COUNT(*) FROM tickets`).Scan(&after); err != nil {
		t.Fatalf("count tickets: %v", err)
	}
	if after != before {
		t.Errorf("rejected adds wrote %d tickets", after-before)
	}
}

func TestEditSetsAndClearsParent(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	epicID, err := Add("epic", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add(epic): %v", err)
	}
	childID, err := Add("child", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add(child): %v", err)
	}

	epic := epicID
	ticket, err := Edit(childID, EditOptions{ParentID: &epic})
	if err != nil {
		t.Fatalf("Edit(set parent): %v", err)
	}
	if ticket.ParentID == nil || *ticket.ParentID != epic {
		t.Fatalf("ticket.ParentID = %v, want %s", ticket.ParentID, epic)
	}

	ticket, err = Edit(childID, EditOptions{ClearParent: true})
	if err != nil {
		t.Fatalf("Edit(clear parent): %v", err)
	}
	if ticket.ParentID != nil {
		t.Fatalf("ticket.ParentID = %v, want nil after clearing", ticket.ParentID)
	}
}

func TestEditRejectsSelfAndCyclicParents(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	firstID, err := Add("first", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add(first): %v", err)
	}
	first := firstID
	if _, err := Edit(first, EditOptions{ParentID: &first}); err == nil || !strings.Contains(err.Error(), "own parent") {
		t.Fatalf("Edit(self parent) error = %v, want a self-parent error", err)
	}

	secondID, err := Add("second", "body", 2, "acme", &first)
	if err != nil {
		t.Fatalf("Add(second, parent=first): %v", err)
	}
	second := secondID

	if _, err := Edit(first, EditOptions{ParentID: &second}); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("Edit(first, parent=second) error = %v, want a cycle error", err)
	}
}

func TestEpicsAreOneLevelDeep(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	top, err := Add("top epic", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add(top): %v", err)
	}
	child, err := Add("child", "body", 2, "acme", &top)
	if err != nil {
		t.Fatalf("Add(child): %v", err)
	}
	loose, err := Add("loose", "body", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add(loose): %v", err)
	}

	tests := []struct {
		name string
		run  func() error
		want string
	}{
		{"add under a child", func() error {
			_, err := Add("grandchild", "body", 2, "acme", &child)
			return err
		}, "one level deep"},
		{"edit a ticket under a child", func() error {
			_, err := Edit(loose, EditOptions{ParentID: &child})
			return err
		}, "one level deep"},
		{"edit an epic into a child", func() error {
			other, err := Add("other epic", "body", 2, "acme", nil)
			if err != nil {
				return err
			}
			_, err = Edit(top, EditOptions{ParentID: &other})
			return err
		}, "epic with 1 children"},
		{"siblings under the same epic", func() error {
			_, err := Add("sibling", "body", 2, "acme", &top)
			return err
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.run()
			if tt.want == "" {
				if err != nil {
					t.Fatalf("error = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestAlreadyNestedTicketsStillWork(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	top, _ := Add("top", "body", 2, "acme", nil)
	mid, _ := Add("mid", "body", 2, "acme", &top)
	leaf, _ := Add("leaf", "body", 2, "acme", nil)
	// Nesting from before the one-level rule.
	if _, err := db.Exec(`UPDATE tickets SET parent_id = ? WHERE id = ?`, mid, leaf); err != nil {
		t.Fatal(err)
	}

	if _, err := Show(leaf); err != nil {
		t.Fatalf("Show(nested): %v", err)
	}
	title := "renamed"
	if _, err := Edit(leaf, EditOptions{Title: &title}); err != nil {
		t.Fatalf("Edit(nested title): %v", err)
	}
	if _, err := Edit(mid, EditOptions{ClearParent: true}); err != nil {
		t.Fatalf("Edit(clear parent of a middle epic): %v", err)
	}
	if _, err := Edit(leaf, EditOptions{ClearParent: true}); err != nil {
		t.Fatalf("Edit(clear nested parent): %v", err)
	}
}

func TestMissingTicketErrors(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	want := "no such ticket: " + missingID
	if _, _, err := Bump(missingID, 1); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Bump missing ticket error = %v, want %s", err, want)
	}
	if err := Done(missingID); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Done missing ticket error = %v, want %s", err, want)
	}
	if err := Remove(missingID, "acme"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Remove missing ticket error = %v, want %s", err, want)
	}
}

func TestRejectAndReopen(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")
	plan := Plan{Ticket: "ac-1", Concepts: []string{"auth"}}

	// newTicket adds a ticket in status, with plan cached when given.
	newTicket := func(t *testing.T, status string, plan *Plan) string {
		t.Helper()
		id64, err := Add("ticket", "", 1, "acme", nil)
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		id := id64
		if plan != nil {
			if err := storePlan(db, id, *plan); err != nil {
				t.Fatalf("storePlan: %v", err)
			}
		}
		if _, err := db.Exec(`UPDATE tickets SET status = ? WHERE id = ?`, status, id); err != nil {
			t.Fatalf("setting status: %v", err)
		}
		return id
	}

	tests := []struct {
		name       string
		op         func(string, string) error
		status     string
		plan       *Plan
		reason     string
		wantErr    string
		wantStatus string
		wantPlan   bool
		wantEvent  string
	}{
		{name: "reject in_progress keeps plan", op: Reject, status: "in_progress", plan: &plan, reason: "wrong approach",
			wantStatus: "in_progress", wantPlan: true, wantEvent: `{"from":"in_progress","reason":"wrong approach"}`},
		{name: "reject done returns to in_progress", op: Reject, status: "done", reason: "missed a case",
			wantStatus: "in_progress", wantEvent: `{"from":"done","reason":"missed a case"}`},
		{name: "reject open refused", op: Reject, status: "open", reason: "x", wantErr: "only in_progress or done"},
		{name: "reject needs reason", op: Reject, status: "done", reason: " ", wantErr: "reason is required"},
		{name: "reopen done clears plan", op: Reopen, status: "done", plan: &plan, reason: "broke in prod",
			wantStatus: "open", wantEvent: `{"reason":"broke in prod"}`},
		{name: "reopen in_progress refused", op: Reopen, status: "in_progress", reason: "x", wantErr: "only done tickets"},
		{name: "reopen needs reason", op: Reopen, status: "done", reason: "", wantErr: "reason is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := newTicket(t, tt.status, tt.plan)
			err := tt.op(id, tt.reason)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("op: %v", err)
			}
			ticket, err := Show(id)
			if err != nil {
				t.Fatalf("Show: %v", err)
			}
			if ticket.Status != tt.wantStatus {
				t.Errorf("status = %q, want %q", ticket.Status, tt.wantStatus)
			}
			if (ticket.Plan != nil) != tt.wantPlan {
				t.Errorf("plan kept = %v, want %v", ticket.Plan != nil, tt.wantPlan)
			}
			events, err := Events(id)
			if err != nil {
				t.Fatalf("Events: %v", err)
			}
			if len(events) == 0 {
				t.Fatal("no events recorded")
			}
			if last := events[len(events)-1]; string(last.Data) != tt.wantEvent {
				t.Errorf("last event %s data = %s, want %s", last.Event, last.Data, tt.wantEvent)
			}
		})
	}

	t.Run("reject done refuses a concept leased since", func(t *testing.T) {
		id := newTicket(t, "done", &plan)
		newTicket(t, "in_progress", &plan)
		if err := Reject(id, "redo"); err == nil || !strings.Contains(err.Error(), "is leased by") {
			t.Fatalf("err = %v, want lease conflict", err)
		}
	})
}

func TestClaim(t *testing.T) {
	tests := []struct {
		name       string
		status     string
		wantStatus string
		wantErr    string
	}{
		{name: "open ticket is claimed", status: "open", wantStatus: "in_progress"},
		{name: "in_progress is refused", status: "in_progress", wantStatus: "in_progress", wantErr: "is in_progress"},
		{name: "blocked is refused", status: "blocked", wantStatus: "blocked", wantErr: "is blocked"},
		{name: "done is refused", status: "done", wantStatus: "done", wantErr: "is done"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestDB(t)
			t.Setenv("TIX_MAX_ACTIVE", "0")
			newProjects(t, "acme")
			id64, err := Add("ticket", "", 2, "acme", nil)
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			id := id64
			if _, err := db.Exec(`UPDATE tickets SET status = ? WHERE id = ?`, tt.status, id); err != nil {
				t.Fatalf("setting status: %v", err)
			}

			claimed, err := Claim(id)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Claim: %v", err)
				}
				if claimed.ID != id || claimed.Status != "in_progress" {
					t.Fatalf("Claim = %+v, want ticket %s in_progress", claimed, id)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Claim error = %v, want it to contain %q", err, tt.wantErr)
			}

			ticket, err := Show(id)
			if err != nil {
				t.Fatalf("Show: %v", err)
			}
			if ticket.Status != tt.wantStatus {
				t.Errorf("status = %q, want %q", ticket.Status, tt.wantStatus)
			}
			events, err := Events(id)
			if err != nil {
				t.Fatalf("Events: %v", err)
			}
			claims := 0
			for _, e := range events {
				if e.Event == "claim" {
					claims++
				}
			}
			wantClaims := 0
			if tt.wantErr == "" {
				wantClaims = 1
			}
			if claims != wantClaims {
				t.Errorf("claim events = %d, want %d", claims, wantClaims)
			}
		})
	}
}

func TestClaimUnknownTicket(t *testing.T) {
	setupTestDB(t)
	if _, err := Claim(missingID); err == nil {
		t.Fatal("Claim(999) succeeded, want an error")
	}
}

func TestClaimAtCapacityLeavesTicketOpen(t *testing.T) {
	setupTestDB(t)
	t.Setenv("TIX_MAX_ACTIVE", "1")
	newProjects(t, "acme")
	for _, title := range []string{"active", "waiting"} {
		if _, err := Add(title, "", 2, "acme", nil); err != nil {
			t.Fatalf("Add(%s): %v", title, err)
		}
	}
	active, err := ClaimNext("acme")
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	waitingID := nthTicket(t, ticketNumber(t, active.ID)+1)

	_, err = Claim(waitingID)
	var full *AtCapacityError
	if !errors.As(err, &full) {
		t.Fatalf("Claim error = %v, want *AtCapacityError", err)
	}
	if len(full.Waiting) != 1 || full.Waiting[0].ID != active.ID {
		t.Errorf("Waiting = %+v, want ticket %s", full.Waiting, active.ID)
	}
	ticket, err := Show(waitingID)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if ticket.Status != "open" {
		t.Errorf("status = %q, want open", ticket.Status)
	}
}

func TestClaimConcurrentlySucceedsOnce(t *testing.T) {
	setupTestDB(t)
	t.Setenv("TIX_MAX_ACTIVE", "0")
	newProjects(t, "acme")
	id, err := Add("ticket", "", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}

	const claimers = 8
	errs := make([]error, claimers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < claimers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = Claim(id)
		}()
	}
	close(start)
	wg.Wait()

	wins := 0
	for _, err := range errs {
		if err == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Errorf("%d claims succeeded, want exactly 1: %v", wins, errs)
	}
}

func TestCheckCapacity(t *testing.T) {
	tests := []struct {
		name       string
		env        string
		projectMax int
		claimed    map[string]int
		wantScope  string
	}{
		{name: "no caps", env: "0", claimed: map[string]int{"acme": 5}},
		{name: "default global cap", env: "", claimed: map[string]int{"acme": 15, "zen": 5}, wantScope: "all projects"},
		{name: "under default global cap", env: "", claimed: map[string]int{"acme": 2}},
		{name: "global cap counts every project", env: "2", claimed: map[string]int{"zen": 2}, wantScope: "all projects"},
		{name: "project cap", env: "0", projectMax: 2, claimed: map[string]int{"acme": 2}, wantScope: "acme"},
		{name: "project cap ignores other projects", env: "0", projectMax: 2, claimed: map[string]int{"acme": 1, "zen": 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestDB(t)
			t.Setenv("TIX_MAX_ACTIVE", tt.env)
			newProjects(t, "acme", "zen")
			if _, err := SetMaxActive("acme", tt.projectMax); err != nil {
				t.Fatalf("SetMaxActive: %v", err)
			}
			for project, n := range tt.claimed {
				for i := 0; i < n; i++ {
					if _, err := Add(fmt.Sprintf("%s %d", project, i), "", 1, project, nil); err != nil {
						t.Fatalf("Add: %v", err)
					}
					if _, err := ClaimNext(project); err != nil {
						t.Fatalf("ClaimNext(%s): %v", project, err)
					}
				}
			}

			err := CheckCapacity("acme")
			if tt.wantScope == "" {
				if err != nil {
					t.Fatalf("CheckCapacity = %v, want nil", err)
				}
				return
			}
			full, ok := err.(*AtCapacityError)
			if !ok {
				t.Fatalf("CheckCapacity = %v, want *AtCapacityError", err)
			}
			if full.Scope != tt.wantScope || len(full.Waiting) != full.Max {
				t.Fatalf("CheckCapacity = %+v, want scope %q with Max waiting tickets", full, tt.wantScope)
			}
		})
	}
}

func TestCheckCapacityRejectsBadEnv(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")
	t.Setenv("TIX_MAX_ACTIVE", "lots")
	if err := CheckCapacity("acme"); err == nil || !strings.Contains(err.Error(), "TIX_MAX_ACTIVE") {
		t.Fatalf("CheckCapacity = %v, want TIX_MAX_ACTIVE error", err)
	}
}

func TestReviewQueue(t *testing.T) {
	setupTestDB(t)
	t.Setenv("TIX_MAX_ACTIVE", "0")
	newProjects(t, "acme", "zen")
	// Each ticket is claimed, then given a cached plan and a plan event at a
	// fixed time so the oldest-first order is deterministic.
	seed := []struct {
		project, state, at string
	}{
		{"acme", ReviewAwaiting, "2026-01-03 00:00:00"},
		{"zen", ReviewAwaiting, "2026-01-01 00:00:00"},
		{"acme", ReviewApproved, "2026-01-02 00:00:00"},
		{"acme", "", "2026-01-02 00:00:00"},
	}
	ids := make([]string, len(seed))
	for i, s := range seed {
		if _, err := Add(fmt.Sprintf("t%d", i), "", 1, s.project, nil); err != nil {
			t.Fatalf("Add: %v", err)
		}
		ticket, err := ClaimNext(s.project)
		if err != nil {
			t.Fatalf("ClaimNext: %v", err)
		}
		ids[i] = ticket.ID
		plan := fmt.Sprintf(`{"path":"plans/%s.md","ticket":"t","review":{"tier":1,"state":%q}}`, ticket.ID, s.state)
		if _, err := db.Exec(`UPDATE tickets SET plan = ? WHERE id = ?`, plan, ticket.ID); err != nil {
			t.Fatalf("setting plan: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO ticket_events (ticket_id, event, at) VALUES (?, 'plan', ?)`, ticket.ID, s.at); err != nil {
			t.Fatalf("inserting plan event: %v", err)
		}
	}

	tests := []struct {
		name    string
		project string
		want    []string
	}{
		{name: "every project, oldest first", project: "", want: []string{ids[1], ids[0]}},
		{name: "one project", project: "acme", want: []string{ids[0]}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			items, err := ReviewQueue(tt.project)
			if err != nil {
				t.Fatalf("ReviewQueue: %v", err)
			}
			var got []string
			for _, item := range items {
				got = append(got, item.ID)
				if item.Plan == nil || item.Plan.Path == "" || item.Since.IsZero() {
					t.Fatalf("item %s missing plan or since: %+v", item.ID, item)
				}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ReviewQueue(%q) = %v, want %v", tt.project, got, tt.want)
			}
		})
	}
}
