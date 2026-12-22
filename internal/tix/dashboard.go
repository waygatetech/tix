package tix

import (
	"fmt"
	"sort"
)

// One database holds every project, so a single view can show the whole backlog
// at once — the thing a tracker that lives inside one repository structurally
// cannot do. Dashboard assembles that view: every project, including one with no
// tickets, each ticket carrying the prefixed reference the CLI prints, and
// rollups so a reader sees the shape of all their work before scrolling.

// statusOrder is the order statuses are presented in, which is the order work
// moves through them rather than alphabetical.
var statusOrder = []string{"open", "in_progress", "done"}

// DashboardTicket is a ticket plus the reference the CLI would print for it, so
// an ID copied off the page can be pasted straight into a command.
type DashboardTicket struct {
	Ticket
	Ref    string `json:"ref"`
	IsEpic bool   `json:"is_epic"`
}

// StatusCount is a presentable tally for one ticket status.
type StatusCount struct {
	Status string `json:"status"`
	Count  int    `json:"count"`
}

// DashboardProject is one project's tickets with the counts that summarize them.
type DashboardProject struct {
	Project      string            `json:"project"`
	Key          string            `json:"key"`
	RepoPath     string            `json:"repo_path,omitempty"`
	StatusCounts map[string]int    `json:"status_counts"`
	Total        int               `json:"total"`
	Tickets      []DashboardTicket `json:"tickets"`
}

// Dashboard is every project's backlog in one value.
type Dashboard struct {
	Projects     []DashboardProject `json:"projects"`
	StatusCounts map[string]int     `json:"status_counts"`
	Total        int                `json:"total"`
	// Statuses and Priorities are the values actually present, so a filter can
	// offer exactly the choices that would match something.
	Statuses   []string `json:"statuses"`
	Priorities []int    `json:"priorities"`
}

// StatusTallies returns every status present across the dashboard in display order.
func (d Dashboard) StatusTallies() []StatusCount {
	return statusTallies(d.StatusCounts)
}

// Done reports how many tickets are finished, which is the numerator of the
// progress a reader is looking for.
func (p DashboardProject) Done() int {
	return p.StatusCounts["done"]
}

// Open reports how many tickets are neither started nor finished.
func (p DashboardProject) Open() int {
	return p.StatusCounts["open"]
}

// InProgress reports how many tickets are claimed.
func (p DashboardProject) InProgress() int {
	return p.StatusCounts["in_progress"]
}

// StatusTallies returns every status present in the project in display order.
func (p DashboardProject) StatusTallies() []StatusCount {
	return statusTallies(p.StatusCounts)
}

// Percent is how much of the project is done, rounded down, and 0 for a project
// with no tickets rather than a division by zero.
func (p DashboardProject) Percent() int {
	if p.Total == 0 {
		return 0
	}
	return p.Done() * 100 / p.Total
}

// DashboardFilter selects which tickets BuildDashboard loads. Counts, Statuses
// and Priorities always cover every ticket, so a filtered view still shows the
// whole shape of the backlog and offers every status as a choice.
type DashboardFilter struct {
	// Statuses loads only tickets with one of these statuses. Empty loads all.
	Statuses []string
	// Exclude skips tickets with one of these statuses.
	Exclude []string
}

// dashboardSummary is what a dashboard needs to know about the tickets it does
// not load: how many there are per project and status, which priorities exist,
// and which tickets have children.
type dashboardSummary struct {
	counts     []projectStatusCount
	priorities map[int]bool
	parentIDs  map[string]bool
}

type projectStatusCount struct {
	project string
	status  string
	count   int
}

// readDashboardSummary aggregates in SQL, so its cost does not grow with the
// number of tickets that are filtered out.
func readDashboardSummary() (dashboardSummary, error) {
	summary := dashboardSummary{priorities: map[int]bool{}, parentIDs: map[string]bool{}}

	rows, err := db.Query(`SELECT project, status, priority, COUNT(*) FROM tickets GROUP BY project, status, priority`)
	if err != nil {
		return summary, fmt.Errorf("counting tickets: %w", err)
	}
	defer rows.Close()
	byKey := map[[2]string]int{}
	var order [][2]string
	for rows.Next() {
		var project, status string
		var priority, count int
		if err := rows.Scan(&project, &status, &priority, &count); err != nil {
			return summary, fmt.Errorf("scanning ticket counts: %w", err)
		}
		key := [2]string{project, status}
		if _, seen := byKey[key]; !seen {
			order = append(order, key)
		}
		byKey[key] += count
		summary.priorities[priority] = true
	}
	if err := rows.Err(); err != nil {
		return summary, fmt.Errorf("counting tickets: %w", err)
	}
	for _, key := range order {
		summary.counts = append(summary.counts, projectStatusCount{key[0], key[1], byKey[key]})
	}

	parents, err := db.Query(`SELECT DISTINCT parent_id FROM tickets WHERE parent_id IS NOT NULL`)
	if err != nil {
		return summary, fmt.Errorf("finding epics: %w", err)
	}
	defer parents.Close()
	for parents.Next() {
		var id string
		if err := parents.Scan(&id); err != nil {
			return summary, fmt.Errorf("scanning epic ids: %w", err)
		}
		summary.parentIDs[id] = true
	}
	if err := parents.Err(); err != nil {
		return summary, fmt.Errorf("finding epics: %w", err)
	}
	return summary, nil
}

// BuildDashboard groups every project's backlog. Projects come from the table
// rather than from the tickets, so a project created ahead of its first ticket
// still shows up — an empty repo is information too. Only tickets that match
// filter are read in full; the rest are counted.
func BuildDashboard(filter DashboardFilter) (Dashboard, error) {
	projects, err := ListProjects()
	if err != nil {
		return Dashboard{}, err
	}
	prefixes, err := Prefixes()
	if err != nil {
		return Dashboard{}, err
	}
	shorts, err := ShortIDMap()
	if err != nil {
		return Dashboard{}, err
	}
	summary, err := readDashboardSummary()
	if err != nil {
		return Dashboard{}, err
	}
	tickets, err := TicketsByStatus(filter.Statuses, filter.Exclude)
	if err != nil {
		return Dashboard{}, err
	}

	board := Dashboard{
		Projects:     make([]DashboardProject, 0, len(projects)),
		StatusCounts: map[string]int{},
	}
	indexes := map[string]int{}
	for _, project := range projects {
		indexes[project.Name] = len(board.Projects)
		board.Projects = append(board.Projects, DashboardProject{
			Project:      project.Name,
			Key:          prefixes[project.Name],
			RepoPath:     project.RepoPath,
			StatusCounts: map[string]int{},
		})
	}
	// A ticket whose project predates the projects table has nowhere else to
	// go, and dropping it would understate the backlog.
	projectIndex := func(name string) int {
		index, ok := indexes[name]
		if !ok {
			index = len(board.Projects)
			indexes[name] = index
			board.Projects = append(board.Projects, DashboardProject{
				Project:      name,
				Key:          prefixes[name],
				StatusCounts: map[string]int{},
			})
		}
		return index
	}

	statuses := map[string]bool{}
	for _, c := range summary.counts {
		project := &board.Projects[projectIndex(c.project)]
		project.StatusCounts[c.status] += c.count
		project.Total += c.count
		board.StatusCounts[c.status] += c.count
		board.Total += c.count
		statuses[c.status] = true
	}
	for _, ticket := range tickets {
		project := &board.Projects[projectIndex(ticket.Project)]
		project.Tickets = append(project.Tickets, DashboardTicket{
			Ticket: ticket,
			Ref:    FormatID(prefixes[ticket.Project], ticket.ID, shorts),
			IsEpic: summary.parentIDs[ticket.ID],
		})
	}
	priorities := summary.priorities

	// Keep each epic's descendants directly beneath it. Finished siblings sink
	// below live siblings, preserving the old dashboard behavior within the
	// hierarchy rather than separating children from their parent.
	for i := range board.Projects {
		board.Projects[i].Tickets = hierarchyTickets(board.Projects[i].Tickets)
	}

	board.Statuses = sortStatuses(statuses)
	board.Priorities = sortedKeys(priorities)
	return board, nil
}

func hierarchyTickets(tickets []DashboardTicket) []DashboardTicket {
	known := make(map[string]bool, len(tickets))
	for _, ticket := range tickets {
		known[ticket.ID] = true
	}

	children := map[string][]DashboardTicket{}
	var roots []DashboardTicket
	for _, ticket := range tickets {
		if ticket.ParentID != nil && known[*ticket.ParentID] {
			children[*ticket.ParentID] = append(children[*ticket.ParentID], ticket)
		} else {
			roots = append(roots, ticket)
		}
	}
	sinkDone := func(group []DashboardTicket) {
		sort.SliceStable(group, func(a, b int) bool {
			return group[a].Status != "done" && group[b].Status == "done"
		})
	}
	sinkDone(roots)
	for id := range children {
		sinkDone(children[id])
	}

	ordered := make([]DashboardTicket, 0, len(tickets))
	visited := map[string]bool{}
	var appendTree func(DashboardTicket)
	appendTree = func(ticket DashboardTicket) {
		if visited[ticket.ID] {
			return
		}
		visited[ticket.ID] = true
		ordered = append(ordered, ticket)
		for _, child := range children[ticket.ID] {
			appendTree(child)
		}
	}
	for _, root := range roots {
		appendTree(root)
	}
	// Parent cycles are rejected by normal writes, but retaining any rows from
	// a hand-edited database is safer than silently dropping them.
	for _, ticket := range tickets {
		appendTree(ticket)
	}
	return ordered
}

// sortStatuses orders the statuses present by where they sit in the workflow,
// with anything unrecognized after them in alphabetical order so a status added
// outside this package is still listed.
func sortStatuses(present map[string]bool) []string {
	statuses := make([]string, 0, len(present))
	for _, status := range statusOrder {
		if present[status] {
			statuses = append(statuses, status)
			delete(present, status)
		}
	}
	rest := make([]string, 0, len(present))
	for status := range present {
		rest = append(rest, status)
	}
	sort.Strings(rest)
	return append(statuses, rest...)
}

func statusTallies(counts map[string]int) []StatusCount {
	present := map[string]bool{}
	for status, count := range counts {
		if count > 0 {
			present[status] = true
		}
	}

	statuses := sortStatuses(present)
	tallies := make([]StatusCount, 0, len(statuses))
	for _, status := range statuses {
		tallies = append(tallies, StatusCount{Status: status, Count: counts[status]})
	}
	return tallies
}

func sortedKeys(present map[int]bool) []int {
	keys := make([]int, 0, len(present))
	for key := range present {
		keys = append(keys, key)
	}
	sort.Ints(keys)
	return keys
}
