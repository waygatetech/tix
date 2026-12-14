// Package mcp exposes tix's ticket operations as MCP tools over stdio.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/waygatetech/tix/internal/tix"
)

// NewServer builds an MCP server exposing tix's authoring operations as tools.
//
// The set is deliberately narrow: writing tickets down, reading them back, and
// correcting them. Claiming and closing tickets belong to whoever does the
// work, so tix_claim_next, tix_done, and tix_rm stay on the CLI rather than
// letting a client here close tickets it never worked on.
//
// The version is the binary's own, threaded from main rather than written here,
// so what a client reads in serverInfo is the build it is talking to instead of
// a literal that stops matching the release tags the first time one is cut.
func NewServer(version string) *mcp.Server {
	return newServer(version, tix.CheckDraftWarnings)
}

// draftWarner returns the warnings a draft earns. It is a parameter so tests
// can register a warning rule without package-level state.
type draftWarner func(title, body string) []*tix.RuleError

func newServer(version string, warn draftWarner) *mcp.Server {
	server := mcp.NewServer(
		&mcp.Implementation{Name: "tix", Version: version},
		&mcp.ServerOptions{Instructions: instructions()},
	)

	mcp.AddTool(server, &mcp.Tool{
		Name: "tix_add",
		Description: "Create a new ticket in a project. Set parent_id to file it under an " +
			"epic and depends_on_ids for tickets that must finish first. The project " +
			"must already exist; call tix_projects to see the names, or pass " +
			"create=true to make a new one.\n" + tix.SizingSummary(),
		InputSchema: inputSchema[addArgs](),
	}, func(ctx context.Context, req *mcp.CallToolRequest, args addArgs) (*mcp.CallToolResult, any, error) {
		return addTicket(ctx, req, args, warn)
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "tix_add_batch",
		Description: "Create several tickets in one project in a single call. Use this " +
			"instead of repeated tix_add whenever a session produces more than one " +
			"ticket, and whenever a plan has phases or areas: put each epic first and " +
			"point its children at it with parent_index (or parent_id for an epic that " +
			"already exists), and express ordering constraints with " +
			"depends_on_indexes / depends_on_ids. Tickets are worked in the order " +
			"listed within a priority, so list them in the order they should be done. " +
			"The project must already exist; call tix_projects to see the " +
			"names, or pass create=true to make a new one.\n" + tix.SizingSummary(),
		InputSchema: inputSchema[addBatchArgs](),
	}, func(ctx context.Context, req *mcp.CallToolRequest, args addBatchArgs) (*mcp.CallToolResult, any, error) {
		return addTicketBatch(ctx, req, args, warn)
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "tix_list",
		Description: "List tickets in a project, optionally filtered by status/priority.",
		InputSchema: inputSchema[listArgs](),
	}, listTool)

	mcp.AddTool(server, &mcp.Tool{
		Name: "tix_search",
		Description: "Search a project's tickets for a term in the title or body. " +
			"Use this before filing a ticket to check whether one already covers " +
			"the same work.",
	}, searchTool)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "tix_show",
		Description: "Show a single ticket by id.",
		InputSchema: inputSchema[showArgs](),
	}, showTool)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "tix_edit",
		Description: "Edit fields of an existing ticket. Only fields provided are changed.",
		InputSchema: inputSchema[editArgs](),
	}, editTool)

	mcp.AddTool(server, &mcp.Tool{
		Name: "tix_note",
		Description: "Append a timestamped handoff note to a ticket: context for whoever " +
			"picks it up next. Notes are append-only and tix_show prints them.",
		InputSchema: inputSchema[noteArgs](),
	}, noteTool)

	mcp.AddTool(server, &mcp.Tool{
		Name: "tix_reorder",
		Description: "Set the work order of tickets: the ids given are moved, in the order " +
			"listed, after every other ticket. Order only breaks ties within a " +
			"priority, so change priority with tix_edit to move a ticket across tiers.",
		InputSchema: inputSchema[reorderArgs](),
	}, reorderTool)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "tix_projects",
		Description: "List all projects with ticket counts per status.",
	}, projectsTool)

	return server
}

// projectRule is the half of the instructions that does not depend on which
// projects exist: a client that picks a name off the list still has to spell it
// the way the list does, and has one explicit way to add a name to it.
const projectRule = "Pass one of those names exactly as written. A name that matches none of " +
	"them is rejected rather than filed somewhere new, so pick from the list " +
	"instead of inventing a project; call tix_projects if the list looks stale. " +
	"Work that genuinely belongs to a project nobody has filed yet goes in with " +
	"create=true on tix_add or tix_add_batch, which registers the name before " +
	"filing the ticket."

// structureRule explains how tickets relate, because a client that does not
// know tix has epics and dependencies fakes them with title prefixes like
// "[POLL-1]" and prose in the body, which nothing in tix can read back.
const structureRule = "Tickets have structure; use it instead of encoding it in titles or bodies. " +
	"An epic is an ordinary ticket that other tickets name as their parent " +
	"(parent_index in tix_add_batch, parent_id in tix_add/tix_edit): when work " +
	"splits into phases or areas, create one epic per area and file each task " +
	"under it, rather than prefixing titles like \"[AREA-1]\". A ticket that " +
	"cannot start until others finish lists them as dependencies " +
	"(depends_on_indexes or depends_on_ids) and stays blocked until they are " +
	"done. Tickets are worked by priority (0 most urgent), then in creation " +
	"order, so file them in the order they should happen; tix_reorder changes " +
	"the order afterwards. Plan a whole breakdown in one tix_add_batch call. " +
	sizeRule

// sizeRule says how big a ticket should be, because spec length does not
// reveal it: a 1,000-character spec can become a 1,000-line change, and a
// ticket that size is far more expensive to run than two halves.
const sizeRule = "Size each ticket before filing it: estimate the lines it will change, " +
	"including tests, and split anything over about 500 into smaller tickets. " +
	"Keep schema and API work in separate tickets from new UI screens. Never " +
	"have a ticket depend on one filed after it."

// instructions tells the client which projects it may file against, because
// nothing else here does: a client that cannot see the list guesses a name, and
// a guessed name is how one backlog becomes four. The list is read once at
// startup, so tix_projects stays the way to see projects created since.
//
// A database that cannot be read is not worth refusing to start over — the
// tools still work, so the instructions fall back to naming the tool that
// answers the same question live.
func instructions() string {
	projects, err := tix.ListProjects()
	if err != nil || len(projects) == 0 {
		return "tix keeps tickets in project-scoped backlogs, and every tool that " +
			"takes a project needs the name of one that exists. Call tix_projects " +
			"for the list. " + projectRule + "\n\n" + structureRule
	}

	var b strings.Builder
	b.WriteString("tix keeps tickets in project-scoped backlogs. These projects exist:\n\n")
	for _, project := range projects {
		fmt.Fprintf(&b, "- %s\n", project.Name)
	}
	b.WriteString("\n")
	b.WriteString(projectRule)
	b.WriteString("\n\n")
	b.WriteString(structureRule)
	return b.String()
}

// Every tool replies with one text block and nothing else.
//
// The SDK derives an output schema from a typed result and then sends that
// result twice — once as structured content, once as its JSON text — so six
// typed tools cost 2,097 measured bytes of schema in every tools/list plus a
// doubled payload on every call. Nothing here consumes the structured half: a
// client reads the reply, and the ids it needs to pass back are in the text.
// Handlers therefore return an `any` result, which is how the SDK is told to
// generate no output schema, and build the text themselves.
//
// The text mirrors the CLI's formatting, which is measurably shorter than the
// JSON it replaced. The one deliberate difference is that ids print as full
// UUIDs rather than the CLI's short <key>-<hex> form: a short form can turn
// ambiguous once a later ticket shares its prefix, and the full UUID a client
// hands back always resolves.
func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// sizingResult turns a sizing rejection into an error reply whose text is the
// JSON payload, so a client can parse the rule, observed value, limit, and
// suggestion instead of reading prose.
func sizingResult(err error) (*mcp.CallToolResult, any, error) {
	var payload string
	var jsonErr error
	var single *tix.SizingError
	var batch *tix.BatchSizingError
	switch {
	case errors.As(err, &single):
		payload, jsonErr = single.JSON()
	case errors.As(err, &batch):
		payload, jsonErr = batch.JSON()
	default:
		return nil, nil, err
	}
	if jsonErr != nil {
		return nil, nil, fmt.Errorf("reporting sizing error: %w", jsonErr)
	}
	res := textResult(payload)
	res.IsError = true
	return res, nil, nil
}

// ticketLine is the one-line form shared by list and the add replies.
func ticketLine(id string, priority int, title string) string {
	return fmt.Sprintf("%s [P%d] %s", id, priority, title)
}

// ticketDetail is the full form: the line, the status and project that a bare
// id does not reveal, when it was last written, and the body.
//
// Only the last write is named, and only here. It is what says whether an
// in_progress ticket is being worked on or was abandoned by an agent that
// died, which a status alone cannot; created_at answers nothing a caller acts
// on, so it stays out of a reply that is paid for by the token.
func ticketDetail(t tix.Ticket) string {
	detail := fmt.Sprintf("%s (%s, %s, updated %s)",
		ticketLine(t.ID, t.Priority, t.Title), t.Status, t.Project,
		t.UpdatedAt.UTC().Format(time.RFC3339))
	if t.ParentID != nil {
		detail += fmt.Sprintf("\nparent: %s", *t.ParentID)
	}
	if len(t.DependsOnIDs) > 0 {
		detail += fmt.Sprintf("\ndepends_on: %s", strings.Join(t.DependsOnIDs, ", "))
	}
	if len(t.BlockedByIDs) > 0 {
		detail += fmt.Sprintf("\nblocked_by: %s", strings.Join(t.BlockedByIDs, ", "))
	}
	if t.Body != "" {
		detail += "\n" + t.Body
	}
	return detail
}

// ticketRef is a ticket id argument: a string ref the CLI would accept (a
// UUID, a hex prefix, either behind the project key) or an integer, which is
// a ticket's legacy number. Integers are accepted for one release so clients
// written against integer ids keep working.
type ticketRef string

func (r *ticketRef) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*r = ticketRef(s)
		return nil
	}
	var n int64
	if err := json.Unmarshal(data, &n); err != nil {
		return fmt.Errorf("ticket id must be a string or an integer, got %s", data)
	}
	*r = ticketRef(strconv.FormatInt(n, 10))
	return nil
}

// inputSchema is the tool's argument schema, with every ticketRef typed as a
// string or an integer: inferred from ticketRef alone it would be string-only,
// and the SDK validates arguments against it before they reach UnmarshalJSON.
func inputSchema[T any]() *jsonschema.Schema {
	schema, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[ticketRef](): {Types: []string{"string", "integer"}},
	}})
	if err != nil {
		// The argument types are fixed at compile time, so this is a
		// programming error rather than anything a caller can cause.
		panic(fmt.Sprintf("inferring tool input schema: %v", err))
	}
	return schema
}

func resolveRef(r ticketRef) (string, error) {
	return tix.ResolveRef(string(r))
}

func resolveRefPtr(r *ticketRef) (*string, error) {
	if r == nil {
		return nil, nil
	}
	id, err := resolveRef(*r)
	return &id, err
}

func resolveRefs(refs []ticketRef) ([]string, error) {
	ids := make([]string, len(refs))
	for i, r := range refs {
		id, err := resolveRef(r)
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	return ids, nil
}

type addArgs struct {
	Title          string      `json:"title" jsonschema:"the ticket title"`
	Body           string      `json:"body" jsonschema:"the ticket body/description"`
	Priority       *int        `json:"priority,omitempty" jsonschema:"priority 0-5, lower is more urgent (default 2)"`
	Project        string      `json:"project" jsonschema:"the project the ticket belongs to; must be an existing project unless create is true"`
	Create         bool        `json:"create,omitempty" jsonschema:"create the project if it does not exist yet"`
	ParentID       *ticketRef  `json:"parent_id,omitempty" jsonschema:"id of a ticket in the same project to group this one under (epic)"`
	DependsOnIDs   []ticketRef `json:"depends_on_ids,omitempty" jsonschema:"ticket ids this ticket depends on; unresolved dependencies make the new ticket blocked"`
	SplitFromID    *ticketRef  `json:"split_from_id,omitempty" jsonschema:"id of a ticket in the same project this one was split off from"`
	EstimatedLines *int        `json:"estimated_lines,omitempty" jsonschema:"estimated lines this ticket will change, tests included; must not be negative"`
}

func addTool(ctx context.Context, req *mcp.CallToolRequest, args addArgs) (*mcp.CallToolResult, any, error) {
	return addTicket(ctx, req, args, tix.CheckDraftWarnings)
}

// warningLines renders warnings as reply lines, each prefixed with prefix.
func warningLines(prefix string, warnings []*tix.RuleError) []string {
	lines := make([]string, 0, len(warnings))
	for _, w := range warnings {
		lines = append(lines, fmt.Sprintf("%swarning: %s", prefix, w.Error()))
	}
	return lines
}

func addTicket(_ context.Context, _ *mcp.CallToolRequest, args addArgs, warn draftWarner) (*mcp.CallToolResult, any, error) {
	if err := tix.CheckDraft(args.Title, args.Body); err != nil {
		return nil, nil, err
	}
	if err := tix.CheckSizing(args.Body); err != nil {
		return sizingResult(err)
	}
	warnings := warn(args.Title, args.Body)
	if args.Project == "" {
		return nil, nil, fmt.Errorf("project is required")
	}
	priority := normalizePriority(args.Priority)
	project, err := resolveProject(args.Project, args.Create)
	if err != nil {
		return nil, nil, err
	}
	parentID, err := resolveRefPtr(args.ParentID)
	if err != nil {
		return nil, nil, fmt.Errorf("parent_id: %w", err)
	}
	dependsOn, err := resolveRefs(args.DependsOnIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("depends_on_ids: %w", err)
	}
	splitFrom, err := resolveRefPtr(args.SplitFromID)
	if err != nil {
		return nil, nil, fmt.Errorf("split_from_id: %w", err)
	}
	id, err := tix.AddEstimated(args.Title, args.Body, priority, project, parentID, splitFrom, args.EstimatedLines, dependsOn...)
	if err != nil {
		return nil, nil, fmt.Errorf("add failed: %w", err)
	}
	// The project is named even though the caller passed one: it was resolved,
	// so this is what tells a caller who guessed at the spelling where the
	// ticket actually landed.
	reply := append([]string{fmt.Sprintf("%s (%s)", ticketLine(id, priority, args.Title), project)}, warningLines("", warnings)...)
	return textResult(strings.Join(reply, "\n")), nil, nil
}

// normalizePriority defaults a missing priority and clamps an out-of-range one
// rather than rejecting it, so one odd number in a batch does not cost the
// caller a round trip.
func normalizePriority(priority *int) int {
	if priority == nil || *priority < 0 || *priority > 5 {
		return 2
	}
	return *priority
}

// resolveProject resolves here rather than leaning on tix.Add so the reply
// names the project the tickets actually landed in, letting a caller that
// guessed at the spelling learn the real one.
func resolveProject(name string, create bool) (string, error) {
	if create {
		project, _, err := tix.EnsureProject(name)
		return project, err
	}
	return tix.ResolveProject(name)
}

type batchTicket struct {
	Title            string      `json:"title" jsonschema:"the ticket title"`
	Body             string      `json:"body" jsonschema:"the ticket body/description"`
	Priority         *int        `json:"priority,omitempty" jsonschema:"priority 0-5, lower is more urgent (default 2)"`
	ParentIndex      *int        `json:"parent_index,omitempty" jsonschema:"zero-based index of an earlier ticket in this batch to use as this ticket's parent (epic)"`
	ParentID         *ticketRef  `json:"parent_id,omitempty" jsonschema:"id of an existing ticket to use as this ticket's parent (epic); conflicts with parent_index"`
	DependsOnIndexes []int       `json:"depends_on_indexes,omitempty" jsonschema:"zero-based indexes of earlier tickets in this batch that must be done before this one"`
	DependsOnIDs     []ticketRef `json:"depends_on_ids,omitempty" jsonschema:"ids of existing tickets that must be done before this one"`
	SplitFromID      *ticketRef  `json:"split_from_id,omitempty" jsonschema:"id of an existing ticket in the same project this one was split off from"`
	EstimatedLines   *int        `json:"estimated_lines,omitempty" jsonschema:"estimated lines this ticket will change, tests included; must not be negative"`
}

type addBatchArgs struct {
	Tickets []batchTicket `json:"tickets" jsonschema:"the tickets to create, in order"`
	Project string        `json:"project" jsonschema:"the project every ticket in the batch belongs to; must be an existing project unless create is true"`
	Create  bool          `json:"create,omitempty" jsonschema:"create the project if it does not exist yet"`
}

func addBatchTool(ctx context.Context, req *mcp.CallToolRequest, args addBatchArgs) (*mcp.CallToolResult, any, error) {
	return addTicketBatch(ctx, req, args, tix.CheckDraftWarnings)
}

func addTicketBatch(_ context.Context, _ *mcp.CallToolRequest, args addBatchArgs, warn draftWarner) (*mcp.CallToolResult, any, error) {
	if len(args.Tickets) == 0 {
		return nil, nil, fmt.Errorf("tickets is required and must not be empty")
	}
	if args.Project == "" {
		return nil, nil, fmt.Errorf("project is required")
	}
	// Validate the whole batch before writing any of it: a batch that is going
	// to be rejected should be rejected whole, not half-inserted.
	var warnings []string
	titles := make([]string, len(args.Tickets))
	bodies := make([]string, len(args.Tickets))
	for i, ticket := range args.Tickets {
		titles[i], bodies[i] = ticket.Title, ticket.Body
	}
	for i, ticket := range args.Tickets {
		if err := tix.CheckDraft(ticket.Title, ticket.Body); err != nil {
			return nil, nil, fmt.Errorf("tickets[%d]: %w", i, err)
		}
		warnings = append(warnings, warningLines(fmt.Sprintf("tickets[%d]: ", i), warn(ticket.Title, ticket.Body))...)
		if ticket.ParentIndex != nil && (*ticket.ParentIndex < 0 || *ticket.ParentIndex >= i) {
			return nil, nil, fmt.Errorf("tickets[%d]: parent_index must identify an earlier ticket in the batch", i)
		}
		if ticket.ParentIndex != nil && ticket.ParentID != nil {
			return nil, nil, fmt.Errorf("tickets[%d]: use either parent_index or parent_id, not both", i)
		}
		for _, dep := range ticket.DependsOnIndexes {
			if dep < 0 || dep >= i {
				return nil, nil, fmt.Errorf("tickets[%d]: depends_on_indexes must identify earlier tickets in the batch", i)
			}
		}
	}
	if err := tix.CheckBatchSizing(titles, bodies); err != nil {
		return sizingResult(err)
	}
	project, err := resolveProject(args.Project, args.Create)
	if err != nil {
		return nil, nil, err
	}

	lines := make([]string, 0, len(args.Tickets))
	ids := make([]string, 0, len(args.Tickets))
	for i, ticket := range args.Tickets {
		priority := normalizePriority(ticket.Priority)
		parentID, err := resolveRefPtr(ticket.ParentID)
		if err != nil {
			return nil, nil, fmt.Errorf("tickets[%d].parent_id: %w", i, err)
		}
		if ticket.ParentIndex != nil {
			parent := ids[*ticket.ParentIndex]
			parentID = &parent
		}
		dependsOn, err := resolveRefs(ticket.DependsOnIDs)
		if err != nil {
			return nil, nil, fmt.Errorf("tickets[%d].depends_on_ids: %w", i, err)
		}
		for _, dep := range ticket.DependsOnIndexes {
			dependsOn = append(dependsOn, ids[dep])
		}
		splitFrom, err := resolveRefPtr(ticket.SplitFromID)
		if err != nil {
			return nil, nil, fmt.Errorf("tickets[%d].split_from_id: %w", i, err)
		}
		id, err := tix.AddEstimated(ticket.Title, ticket.Body, priority, project, parentID, splitFrom, ticket.EstimatedLines, dependsOn...)
		if err != nil {
			// Name what did land so the caller can retry the rest instead of
			// re-sending the whole batch and duplicating tickets. The ids go in
			// the error because an error reply carries no payload of its own.
			return nil, nil, fmt.Errorf("add failed for tickets[%d] (%d of %d already created: %s): %w",
				i, len(lines), len(args.Tickets), strings.Join(lines, "; "), err)
		}
		ids = append(ids, id)
		lines = append(lines, ticketLine(id, priority, ticket.Title))
	}
	reply := append([]string{fmt.Sprintf("created %d in %s", len(lines), project)}, lines...)
	return textResult(strings.Join(append(reply, warnings...), "\n")), nil, nil
}

type listArgs struct {
	Project  string     `json:"project" jsonschema:"the project to list tickets for"`
	All      bool       `json:"all,omitempty" jsonschema:"include tickets in all statuses, not just open ones"`
	Status   string     `json:"status,omitempty" jsonschema:"filter by exact status (e.g. open, in_progress, done)"`
	Priority *int       `json:"priority,omitempty" jsonschema:"filter by exact priority"`
	Limit    int        `json:"limit,omitempty" jsonschema:"limit the number of tickets returned (0 = no limit)"`
	ParentID *ticketRef `json:"parent_id,omitempty" jsonschema:"only tickets grouped under this parent ticket id (epic)"`
}

func listTool(_ context.Context, _ *mcp.CallToolRequest, args listArgs) (*mcp.CallToolResult, any, error) {
	if args.Project == "" {
		return nil, nil, fmt.Errorf("project is required")
	}
	if args.Limit < 0 {
		return nil, nil, fmt.Errorf("limit must be >= 0")
	}
	parentID, err := resolveRefPtr(args.ParentID)
	if err != nil {
		return nil, nil, fmt.Errorf("parent_id: %w", err)
	}
	tickets, err := tix.ListTickets(tix.ListOptions{
		Project:  args.Project,
		ShowAll:  args.All,
		Status:   args.Status,
		Priority: args.Priority,
		Limit:    args.Limit,
		ParentID: parentID,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list failed: %w", err)
	}
	// An empty list says so rather than returning a blank reply, which reads as
	// a failed call.
	if len(tickets) == 0 {
		return textResult("no tickets"), nil, nil
	}
	return textResult(ticketLines(tickets)), nil, nil
}

// ticketLines renders a set of tickets one per line, the way the CLI does.
func ticketLines(tickets []tix.Ticket) string {
	lines := make([]string, len(tickets))
	for i, t := range tickets {
		// Done tickets are marked the way the CLI marks them, since a list that
		// includes them otherwise looks like a list of open work.
		marker := ""
		if t.Status == "done" {
			marker = "x "
		}
		lines[i] = marker + ticketLine(t.ID, t.Priority, t.Title)
	}
	return strings.Join(lines, "\n")
}

type searchArgs struct {
	Project  string `json:"project" jsonschema:"the project to search tickets in"`
	Query    string `json:"query" jsonschema:"the term to look for in ticket titles and bodies; matching ignores case and is a plain substring match"`
	Status   string `json:"status,omitempty" jsonschema:"limit the search to one status (e.g. open, in_progress, done); by default every status is searched"`
	Priority *int   `json:"priority,omitempty" jsonschema:"filter by exact priority"`
	Limit    int    `json:"limit,omitempty" jsonschema:"limit the number of tickets returned (0 = no limit)"`
}

func searchTool(_ context.Context, _ *mcp.CallToolRequest, args searchArgs) (*mcp.CallToolResult, any, error) {
	if args.Project == "" {
		return nil, nil, fmt.Errorf("project is required")
	}
	if strings.TrimSpace(args.Query) == "" {
		return nil, nil, fmt.Errorf("query is required")
	}
	if args.Limit < 0 {
		return nil, nil, fmt.Errorf("limit must be >= 0")
	}
	tickets, err := tix.ListTickets(tix.ListOptions{
		Project: args.Project,
		// Done tickets are searched too: work that already shipped makes a new
		// ticket just as duplicate as an open one does, and checking for
		// duplicates is what this tool is for.
		ShowAll:  true,
		Status:   args.Status,
		Query:    args.Query,
		Priority: args.Priority,
		Limit:    args.Limit,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("search failed: %w", err)
	}
	// The term is echoed because an empty result is the answer a caller acts on,
	// and it should be obvious which spelling produced it.
	if len(tickets) == 0 {
		return textResult(fmt.Sprintf("no tickets matching %q", args.Query)), nil, nil
	}
	return textResult(ticketLines(tickets)), nil, nil
}

type showArgs struct {
	ID ticketRef `json:"id" jsonschema:"the ticket id"`
}

func showTool(_ context.Context, _ *mcp.CallToolRequest, args showArgs) (*mcp.CallToolResult, any, error) {
	id, err := resolveRef(args.ID)
	if err != nil {
		return nil, nil, err
	}
	ticket, err := tix.Show(id)
	if err != nil {
		return nil, nil, err
	}
	notes, err := tix.Notes(id)
	if err != nil {
		return nil, nil, err
	}
	detail := ticketDetail(ticket)
	if len(notes) > 0 {
		detail += "\nnotes:"
		for _, n := range notes {
			detail += fmt.Sprintf("\n%s %s", n.At.UTC().Format(time.RFC3339), strings.TrimSpace(n.Body))
		}
	}
	return textResult(detail), nil, nil
}

type noteArgs struct {
	ID   ticketRef `json:"id" jsonschema:"the ticket id"`
	Body string    `json:"body" jsonschema:"the note: what was done, what was decided and by whom, what's next, files touched"`
}

func noteTool(_ context.Context, _ *mcp.CallToolRequest, args noteArgs) (*mcp.CallToolResult, any, error) {
	id, err := resolveRef(args.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("note failed: %w", err)
	}
	if err := tix.Note(id, args.Body); err != nil {
		return nil, nil, fmt.Errorf("note failed: %w", err)
	}
	return textResult(fmt.Sprintf("noted %s", id)), nil, nil
}

type editArgs struct {
	ID                ticketRef    `json:"id" jsonschema:"the ticket id"`
	Title             *string      `json:"title,omitempty" jsonschema:"new ticket title"`
	Body              *string      `json:"body,omitempty" jsonschema:"new ticket body"`
	Status            *string      `json:"status,omitempty" jsonschema:"new ticket status (e.g. open, in_progress, done)"`
	Priority          *int         `json:"priority,omitempty" jsonschema:"new ticket priority"`
	Project           *string      `json:"project,omitempty" jsonschema:"new project name"`
	ParentID          *ticketRef   `json:"parent_id,omitempty" jsonschema:"id of a ticket in the same project to group this one under (epic)"`
	ClearParent       bool         `json:"clear_parent,omitempty" jsonschema:"remove this ticket's parent; conflicts with parent_id"`
	DependsOnIDs      *[]ticketRef `json:"depends_on_ids,omitempty" jsonschema:"replace the ticket ids this ticket depends on"`
	ClearDependencies bool         `json:"clear_dependencies,omitempty" jsonschema:"remove this ticket's dependencies; conflicts with depends_on_ids"`
}

func editTool(_ context.Context, _ *mcp.CallToolRequest, args editArgs) (*mcp.CallToolResult, any, error) {
	if args.ParentID != nil && args.ClearParent {
		return nil, nil, fmt.Errorf("use either parent_id or clear_parent, not both")
	}
	if args.DependsOnIDs != nil && args.ClearDependencies {
		return nil, nil, fmt.Errorf("use either depends_on_ids or clear_dependencies, not both")
	}
	id, err := resolveRef(args.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("edit failed: %w", err)
	}
	parentID, err := resolveRefPtr(args.ParentID)
	if err != nil {
		return nil, nil, fmt.Errorf("parent_id: %w", err)
	}
	var dependsOn *[]string
	if args.DependsOnIDs != nil {
		ids, err := resolveRefs(*args.DependsOnIDs)
		if err != nil {
			return nil, nil, fmt.Errorf("depends_on_ids: %w", err)
		}
		dependsOn = &ids
	}
	ticket, err := tix.Edit(id, tix.EditOptions{
		Title:             args.Title,
		Body:              args.Body,
		Status:            args.Status,
		Priority:          args.Priority,
		Project:           args.Project,
		ParentID:          parentID,
		ClearParent:       args.ClearParent,
		DependsOnIDs:      dependsOn,
		ClearDependencies: args.ClearDependencies,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("edit failed: %w", err)
	}
	// The full detail, not just the fields that changed: an edit is where a
	// caller most wants to see what the ticket now says.
	return textResult(ticketDetail(ticket)), nil, nil
}

type reorderArgs struct {
	IDs []ticketRef `json:"ids" jsonschema:"ticket ids in the order they should be worked"`
}

func reorderTool(_ context.Context, _ *mcp.CallToolRequest, args reorderArgs) (*mcp.CallToolResult, any, error) {
	ids, err := resolveRefs(args.IDs)
	if err != nil {
		return nil, nil, fmt.Errorf("reorder failed: %w", err)
	}
	if err := tix.Reorder(ids); err != nil {
		return nil, nil, fmt.Errorf("reorder failed: %w", err)
	}
	return textResult("reordered: " + strings.Join(ids, " -> ")), nil, nil
}

func projectsTool(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	projects, err := tix.Projects()
	if err != nil {
		return nil, nil, fmt.Errorf("projects failed: %w", err)
	}
	if len(projects) == 0 {
		return textResult("no projects"), nil, nil
	}
	lines := make([]string, len(projects))
	for i, project := range projects {
		// The CLI names each project's id prefix here; this reply leaves it out
		// because the replies name tickets by full UUID, so a caller never needs
		// the prefix to pass an id back.
		lines[i] = fmt.Sprintf("%s %s total=%d",
			project.Project, tix.FormatStatusCounts(project.StatusCounts), project.Total)
	}
	return textResult(strings.Join(lines, "\n")), nil, nil
}
