package tix

import (
	"reflect"
	"slices"
	"testing"

	_ "modernc.org/sqlite"
)

func TestBuildDashboardGroupsEveryProject(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	if _, err := Add("fix login", "cannot log in", 0, "acme", nil); err != nil {
		t.Fatalf("Add: %v", err)
	}
	blocker, err := Add("restore config", "", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := Add("deploy app", "", 1, "acme", nil, blocker); err != nil {
		t.Fatalf("Add: %v", err)
	}
	shipped, err := Add("ship docs", "", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := Add("tune cache", "", 1, "zen", nil); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := Done(shipped); err != nil {
		t.Fatalf("Done: %v", err)
	}

	board, err := BuildDashboard(DashboardFilter{})
	if err != nil {
		t.Fatalf("BuildDashboard: %v", err)
	}

	if board.Total != 5 {
		t.Fatalf("Total = %d, want 5", board.Total)
	}
	want := map[string]int{"open": 3, "blocked": 1, "done": 1}
	if !reflect.DeepEqual(board.StatusCounts, want) {
		t.Fatalf("StatusCounts = %v, want %v", board.StatusCounts, want)
	}
	wantTallies := []StatusCount{{Status: "open", Count: 3}, {Status: "done", Count: 1}, {Status: "blocked", Count: 1}}
	if !reflect.DeepEqual(board.StatusTallies(), wantTallies) {
		t.Fatalf("StatusTallies = %v, want %v", board.StatusTallies(), wantTallies)
	}
	if got := []string{board.Projects[0].Project, board.Projects[1].Project}; !reflect.DeepEqual(got, []string{"acme", "zen"}) {
		t.Fatalf("projects = %v, want [acme zen]", got)
	}

	acme := board.Projects[0]
	if acme.Total != 4 || acme.Open() != 2 || acme.Done() != 1 || acme.StatusCounts["blocked"] != 1 {
		t.Fatalf("acme counts = total %d open %d done %d blocked %d, want 4/2/1/1", acme.Total, acme.Open(), acme.Done(), acme.StatusCounts["blocked"])
	}
	if acme.Percent() != 25 {
		t.Fatalf("acme Percent() = %d, want 25", acme.Percent())
	}
	if len(acme.Tickets) != 4 {
		t.Fatalf("acme tickets = %d, want 4", len(acme.Tickets))
	}
	dependent := acme.Tickets[2]
	if dependent.Title != "deploy app" || !reflect.DeepEqual(dependent.DependsOnIDs, []string{blocker}) || !reflect.DeepEqual(dependent.BlockedByIDs, []string{blocker}) {
		t.Fatalf("dependent ticket = %+v, want hydrated dependency on %s", dependent, blocker)
	}
}

// A ticket's reference is what a reader copies off the page into a command, so
// it has to be the prefixed form the CLI prints rather than the raw row ID.
func TestBuildDashboardUsesPrefixedRefs(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	id, err := Add("fix login", "", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := SetPrefix("acme", "ac"); err != nil {
		t.Fatalf("SetPrefix: %v", err)
	}

	board, err := BuildDashboard(DashboardFilter{})
	if err != nil {
		t.Fatalf("BuildDashboard: %v", err)
	}

	want, err := RefFor("acme", id)
	if err != nil {
		t.Fatalf("RefFor: %v", err)
	}
	if got := board.Projects[0].Tickets[0].Ref; got != want {
		t.Fatalf("Ref = %q, want %q", got, want)
	}
	if board.Projects[0].Key != "ac" {
		t.Fatalf("Key = %q, want %q", board.Projects[0].Key, "ac")
	}
}

func TestBuildDashboardIdentifiesEpics(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	epicID, err := Add("release", "", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add epic: %v", err)
	}
	epic := epicID
	if _, err := Add("unrelated", "", 1, "acme", nil); err != nil {
		t.Fatalf("Add unrelated: %v", err)
	}
	if _, err := Add("ship binary", "", 2, "acme", &epic); err != nil {
		t.Fatalf("Add child: %v", err)
	}

	board, err := BuildDashboard(DashboardFilter{})
	if err != nil {
		t.Fatalf("BuildDashboard: %v", err)
	}
	if !board.Projects[0].Tickets[0].IsEpic {
		t.Fatalf("parent ticket is not marked as an epic: %+v", board.Projects[0].Tickets[0])
	}
	if got := []string{board.Projects[0].Tickets[0].Title, board.Projects[0].Tickets[1].Title}; !reflect.DeepEqual(got, []string{"release", "ship binary"}) {
		t.Fatalf("epic hierarchy order = %v, want parent followed by child", got)
	}
	if board.Projects[0].Tickets[1].IsEpic {
		t.Fatalf("leaf child is marked as an epic: %+v", board.Projects[0].Tickets[1])
	}
}

// A project created ahead of its first ticket is still part of the cross-repo
// picture: "nothing filed here yet" is information.
func TestBuildDashboardKeepsEmptyProjects(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "empty")

	if _, err := Add("fix login", "", 2, "acme", nil); err != nil {
		t.Fatalf("Add: %v", err)
	}

	board, err := BuildDashboard(DashboardFilter{})
	if err != nil {
		t.Fatalf("BuildDashboard: %v", err)
	}

	if len(board.Projects) != 2 {
		t.Fatalf("projects = %d, want 2", len(board.Projects))
	}
	blank := board.Projects[1]
	if blank.Project != "empty" || blank.Total != 0 || len(blank.Tickets) != 0 {
		t.Fatalf("empty project = %+v, want a zero-ticket entry", blank)
	}
	if blank.Percent() != 0 {
		t.Fatalf("Percent() = %d, want 0 for an empty project", blank.Percent())
	}
}

// Done tickets sink to the bottom of their project so showing them never pushes
// live work down the page.
func TestBuildDashboardSinksDoneTickets(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	first, err := Add("finish first", "", 0, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := Add("still open", "", 1, "acme", nil); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := Add("also open", "", 2, "acme", nil); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := Done(first); err != nil {
		t.Fatalf("Done: %v", err)
	}

	board, err := BuildDashboard(DashboardFilter{})
	if err != nil {
		t.Fatalf("BuildDashboard: %v", err)
	}

	var titles []string
	for _, ticket := range board.Projects[0].Tickets {
		titles = append(titles, ticket.Title)
	}
	if !reflect.DeepEqual(titles, []string{"still open", "also open", "finish first"}) {
		t.Fatalf("ticket order = %v, want open tickets in priority order then the done one", titles)
	}
}

// A status filter decides which tickets are loaded, but the counts, the status
// choices, and the epic markers still describe the whole backlog.
func TestBuildDashboardFilterLoadsOnlySelectedStatuses(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	epic, err := Add("release epic", "", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	child, err := Add("release child", "", 2, "acme", &epic)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	// A second open child keeps the epic open when the first one finishes.
	if _, err := Add("release sibling", "", 2, "acme", &epic); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := Add("still open", "", 1, "acme", nil); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := Add("zen open", "", 3, "zen", nil); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := Done(child); err != nil {
		t.Fatalf("Done: %v", err)
	}

	tests := []struct {
		name       string
		filter     DashboardFilter
		wantTitles []string
	}{
		{name: "empty filter loads everything", filter: DashboardFilter{}, wantTitles: []string{"release epic", "release child", "release sibling", "still open", "zen open"}},
		{name: "include one status", filter: DashboardFilter{Statuses: []string{"done"}}, wantTitles: []string{"release child"}},
		{name: "exclude done", filter: DashboardFilter{Exclude: []string{"done"}}, wantTitles: []string{"release epic", "release sibling", "still open", "zen open"}},
		{name: "unknown status loads nothing", filter: DashboardFilter{Statuses: []string{"bogus"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			board, err := BuildDashboard(tc.filter)
			if err != nil {
				t.Fatalf("BuildDashboard: %v", err)
			}

			var titles []string
			for _, project := range board.Projects {
				for _, ticket := range project.Tickets {
					titles = append(titles, ticket.Title)
				}
			}
			slices.Sort(titles)
			want := slices.Clone(tc.wantTitles)
			slices.Sort(want)
			if !slices.Equal(titles, want) {
				t.Fatalf("loaded %v, want %v", titles, want)
			}

			// Whatever was loaded, the summary covers all five tickets.
			if board.Total != 5 || board.StatusCounts["done"] != 1 || board.StatusCounts["open"] != 4 {
				t.Errorf("Total = %d, StatusCounts = %v, want 5 tickets with 1 done", board.Total, board.StatusCounts)
			}
			if !slices.Equal(board.Statuses, []string{"open", "done"}) || !slices.Equal(board.Priorities, []int{1, 2, 3}) {
				t.Errorf("Statuses = %v, Priorities = %v, want every present value", board.Statuses, board.Priorities)
			}
			acme := board.Projects[0]
			if acme.Project != "acme" || acme.Total != 4 || acme.Done() != 1 || acme.Percent() != 25 {
				t.Errorf("acme = %+v, want 4 tickets, 1 done, 25%%", acme)
			}
			for _, ticket := range acme.Tickets {
				if ticket.Title == "release epic" && !ticket.IsEpic {
					t.Error("release epic is not marked as an epic")
				}
			}
		})
	}
}

func TestBuildDashboardListsPresentStatusesAndPriorities(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	if _, err := Add("claim me", "", 1, "acme", nil); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := Add("leave me", "", 3, "acme", nil); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := ClaimNext("acme"); err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}

	board, err := BuildDashboard(DashboardFilter{})
	if err != nil {
		t.Fatalf("BuildDashboard: %v", err)
	}

	// Statuses come back in workflow order, not alphabetical, and only the ones
	// actually present are offered as filters.
	if !reflect.DeepEqual(board.Statuses, []string{"open", "in_progress"}) {
		t.Fatalf("Statuses = %v, want [open in_progress]", board.Statuses)
	}
	if !reflect.DeepEqual(board.Priorities, []int{1, 3}) {
		t.Fatalf("Priorities = %v, want [1 3]", board.Priorities)
	}
}

func TestBuildDashboardOnEmptyDatabase(t *testing.T) {
	setupTestDB(t)

	board, err := BuildDashboard(DashboardFilter{})
	if err != nil {
		t.Fatalf("BuildDashboard: %v", err)
	}

	if board.Total != 0 || len(board.Projects) != 0 {
		t.Fatalf("board = %+v, want no projects and no tickets", board)
	}
	if len(board.Statuses) != 0 || len(board.Priorities) != 0 {
		t.Fatalf("filters = %v / %v, want both empty", board.Statuses, board.Priorities)
	}
}

func TestSortStatusesPutsUnknownStatusesLast(t *testing.T) {
	got := sortStatuses(map[string]bool{"done": true, "blocked": true, "open": true, "archived": true})
	if !reflect.DeepEqual(got, []string{"open", "done", "archived", "blocked"}) {
		t.Fatalf("sortStatuses = %v, want [open done archived blocked]", got)
	}
}
