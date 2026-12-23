package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/waygatetech/tix/internal/tix"
	_ "modernc.org/sqlite"
)

func setupTestDB(t *testing.T) {
	t.Helper()

	t.Setenv("TIX_DB", t.TempDir()+"/tix.db")
	if err := tix.InitDB(); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(tix.CloseDB)
}

func ptr(i int) *int { return &i }

func refPtr(r ticketRef) *ticketRef { return &r }

// numberTickets gives every ticket without one a legacy number equal to its
// rowid. Ids that are integers, or all-digit strings, resolve as legacy
// numbers, so this is what lets a test address tickets it just created as
// 1, 2, 3.
func numberTickets(t *testing.T) {
	t.Helper()
	raw, err := sql.Open("sqlite", os.Getenv("TIX_DB"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE tickets SET legacy_id = rowid WHERE legacy_id IS NULL`); err != nil {
		t.Fatalf("numbering tickets: %v", err)
	}
}

var uuidInText = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// numbered rewrites every ticket UUID in a reply to its legacy number, so
// expectations can name tickets 1, 2, 3.
func numbered(t *testing.T, text string) string {
	t.Helper()
	return uuidInText.ReplaceAllStringFunc(text, func(id string) string {
		return strconv.Itoa(legacyNumber(t, id))
	})
}

// legacyID is the id of the ticket numbered n.
func legacyID(t *testing.T, n int) string {
	t.Helper()
	id, err := tix.ResolveRef(strconv.Itoa(n))
	if err != nil {
		t.Fatalf("ticket %d: %v", n, err)
	}
	return id
}

// legacyNumber numbers every ticket and returns id's number.
func legacyNumber(t *testing.T, id string) int {
	t.Helper()
	numberTickets(t)
	raw, err := sql.Open("sqlite", os.Getenv("TIX_DB"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer raw.Close()
	var n int
	if err := raw.QueryRow(`SELECT legacy_id FROM tickets WHERE id = ?`, id).Scan(&n); err != nil {
		t.Fatalf("legacy number of %s: %v", id, err)
	}
	return n
}

// resultText pulls the reply's single text block out, failing if the reply is
// shaped any other way: one text block and nothing else is the contract these
// tools now keep.
func resultText(t *testing.T, res *mcpsdk.CallToolResult) string {
	t.Helper()

	if res == nil {
		t.Fatal("result is nil, want one text block")
	}
	if len(res.Content) != 1 {
		t.Fatalf("result has %d content blocks, want 1", len(res.Content))
	}
	if res.StructuredContent != nil {
		t.Fatalf("result carries structured content %v, want the text block alone", res.StructuredContent)
	}
	text, ok := res.Content[0].(*mcpsdk.TextContent)
	if !ok {
		t.Fatalf("content block is %T, want *mcp.TextContent", res.Content[0])
	}
	return text.Text
}

func TestInstructionsNameTheProjectsThatExist(t *testing.T) {
	setupTestDB(t)

	// With nothing in the table there is no list to hand over, so the client is
	// pointed at the tool that will have one later.
	empty := instructions()
	if !strings.Contains(empty, "tix_projects") {
		t.Fatalf("instructions with no projects = %q, want them to name tix_projects", empty)
	}

	for _, name := range []string{"frontend", "Brainstorm-Output"} {
		if _, err := tix.CreateProject(tix.Project{Name: name}); err != nil {
			t.Fatalf("CreateProject(%q): %v", name, err)
		}
	}

	got := instructions()
	for _, name := range []string{"frontend", "Brainstorm-Output"} {
		if !strings.Contains(got, name) {
			t.Errorf("instructions = %q, want them to list project %q", got, name)
		}
	}
	// Listing the names is only half of it: without the rule a client still
	// treats a name it invented as good as one off the list.
	if !strings.Contains(got, "create=true") {
		t.Errorf("instructions = %q, want them to name the way to add a project", got)
	}
	// Without the structure rule a client fakes epics and dependencies with
	// title prefixes, so both lists of instructions have to carry it.
	for _, text := range []string{empty, got} {
		for _, want := range []string{"parent_index", "depends_on_indexes", "tix_reorder", "about 500", "UI screens", "filed after it"} {
			if !strings.Contains(text, want) {
				t.Errorf("instructions = %q, want them to explain %q", text, want)
			}
		}
	}
}

func TestNewServerCarriesInstructions(t *testing.T) {
	setupTestDB(t)

	if _, err := tix.CreateProject(tix.Project{Name: "frontend"}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	// The instructions only matter if they reach the client, which is what a
	// server built with nil options never did.
	ctx := context.Background()
	clientSession := connect(t, ctx)

	if got := clientSession.InitializeResult().Instructions; !strings.Contains(got, "frontend") {
		t.Fatalf("instructions the client received = %q, want them to list project %q", got, "frontend")
	}
}

// TestAddToolDescriptionsCarrySizing covers clients that never surface the
// server instructions: the sizing guidance has to reach them through the tools
// they file tickets with, whether one at a time or in a batch.
func TestAddToolDescriptionsCarrySizing(t *testing.T) {
	setupTestDB(t)

	ctx := context.Background()
	tools, err := connect(t, ctx).ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	descriptions := make(map[string]string, len(tools.Tools))
	for _, tool := range tools.Tools {
		descriptions[tool.Name] = tool.Description
	}

	for _, name := range []string{"tix_add", "tix_add_batch"} {
		t.Run(name, func(t *testing.T) {
			got, ok := descriptions[name]
			if !ok {
				t.Fatalf("tools/list has no %s", name)
			}
			if !strings.Contains(got, tix.SizingSummary()) {
				t.Fatalf("%s description = %q, want it to carry the sizing rule", name, got)
			}
		})
	}
}

// connect wires a client to a server over the in-memory transport and hands
// back the client session, closing both when the test ends.
func connect(t *testing.T, ctx context.Context) *mcpsdk.ClientSession {
	t.Helper()

	serverTransport, clientTransport := mcpsdk.NewInMemoryTransports()
	serverSession, err := NewServer(testVersion).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { serverSession.Close() })

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0.0.1"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { clientSession.Close() })
	return clientSession
}

// An id argument takes a string ref or an integer legacy number. Both go
// through the real protocol here, because the SDK validates arguments
// against the advertised schema before a handler sees them.
func TestIDArgumentsTakeStringsOrIntegers(t *testing.T) {
	setupTestDB(t)
	ctx := context.Background()
	if _, _, err := tix.EnsureProject("acme"); err != nil {
		t.Fatalf("EnsureProject: %v", err)
	}
	id, err := tix.Add("fix login", "it 500s", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	numberTickets(t)
	session := connect(t, ctx)

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	wantIDs := map[string][]string{
		"tix_add":       {"parent_id", "depends_on_ids", "split_from_id"},
		"tix_add_batch": {"tickets.parent_id", "tickets.depends_on_ids", "tickets.split_from_id"},
		"tix_list":      {"parent_id"},
		"tix_show":      {"id"},
		"tix_edit":      {"id", "parent_id", "depends_on_ids"},
		"tix_note":      {"id"},
		"tix_reorder":   {"ids"},
	}
	for _, tool := range tools.Tools {
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("marshal %s schema: %v", tool.Name, err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("decode %s schema: %v", tool.Name, err)
		}
		for _, path := range wantIDs[tool.Name] {
			if got := idType(schema, strings.Split(path, ".")); !reflect.DeepEqual(got, []any{"string", "integer"}) {
				t.Errorf("%s %s type = %v, want [string integer]", tool.Name, path, got)
			}
		}
	}

	for _, tc := range []struct {
		name string
		id   any
	}{
		{"full uuid", id},
		{"hex prefix", id[:8]},
		{"key and prefix", "ac-" + id[:8]},
		{"integer legacy number", 1},
		{"string legacy number", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "tix_show", Arguments: map[string]any{"id": tc.id}})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if res.IsError {
				t.Fatalf("tix_show(%v) failed: %s", tc.id, resultText(t, res))
			}
			if got := resultText(t, res); !strings.HasPrefix(got, id+" [P2] fix login") {
				t.Errorf("tix_show(%v) = %q, want it to name %s", tc.id, got, id)
			}
		})
	}

	res, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "tix_show", Arguments: map[string]any{"id": true}})
	if err == nil && !res.IsError {
		t.Error("tix_show(true) succeeded, want a rejected id")
	}
}

// idType follows path through a decoded schema's properties, stepping into
// array items, and returns the type of the id it ends on: the items' type for
// a list of ids.
func idType(schema map[string]any, path []string) any {
	node := schema
	for _, name := range path {
		if items, ok := node["items"].(map[string]any); ok {
			node = items
		}
		props, _ := node["properties"].(map[string]any)
		node, _ = props[name].(map[string]any)
		if node == nil {
			return nil
		}
	}
	if items, ok := node["items"].(map[string]any); ok {
		node = items
	}
	return node["type"]
}

// testVersion is deliberately not a plausible release number, so a test that
// passes cannot be one that matched a literal left in the server.
const testVersion = "v9.9.9-test"

// TestServerReportsTheBuildVersion pins the version to what the caller passed:
// it used to be written in the source, where it would have gone stale against
// the release tags the first time one was cut past it.
func TestServerReportsTheBuildVersion(t *testing.T) {
	setupTestDB(t)

	got := connect(t, context.Background()).InitializeResult().ServerInfo
	if got.Name != "tix" {
		t.Errorf("serverInfo name = %q, want %q", got.Name, "tix")
	}
	if got.Version != testVersion {
		t.Errorf("serverInfo version = %q, want the version passed to NewServer, %q", got.Version, testVersion)
	}
}

func TestAddBatchCreatesEveryTicket(t *testing.T) {
	setupTestDB(t)

	_, _, err := addBatchTool(context.Background(), nil, addBatchArgs{
		Project: "Brainstorm-Output",
		Create:  true,
		Tickets: []batchTicket{
			{Title: "first", Body: "one"},
			{Title: "second", Body: "two", Priority: ptr(0)},
			{Title: "third", Body: "three", Priority: ptr(9)},
		},
	})
	if err != nil {
		t.Fatalf("addBatchTool: %v", err)
	}

	res, _, err := addBatchTool(context.Background(), nil, addBatchArgs{
		Project: "brainstormoutput",
		Tickets: []batchTicket{{Title: "fourth", Body: "four"}},
	})
	if err != nil {
		t.Fatalf("addBatchTool into the existing project: %v", err)
	}
	// The second call spells the project differently, so the reply naming the
	// resolved name is what tells the caller the tickets share one project.
	if got := resultText(t, res); !strings.Contains(got, "Brainstorm-Output") {
		t.Fatalf("reply = %q, want it to name the resolved project %q", got, "Brainstorm-Output")
	}

	tickets, err := tix.ListTickets(tix.ListOptions{Project: "Brainstorm-Output"})
	if err != nil {
		t.Fatalf("ListTickets: %v", err)
	}
	if len(tickets) != 4 {
		t.Fatalf("got %d tickets, want 4", len(tickets))
	}

	byTitle := map[string]tix.Ticket{}
	for _, ticket := range tickets {
		byTitle[ticket.Title] = ticket
	}
	for _, want := range []struct {
		title    string
		body     string
		priority int
	}{
		{"first", "one", 2},
		{"second", "two", 0},
		{"third", "three", 2}, // out of range, clamped to the default
		{"fourth", "four", 2},
	} {
		got, ok := byTitle[want.title]
		if !ok {
			t.Fatalf("ticket %q was not created", want.title)
		}
		if got.Body != want.body || got.Priority != want.priority {
			t.Errorf("ticket %q = body %q priority %d, want body %q priority %d",
				want.title, got.Body, got.Priority, want.body, want.priority)
		}
	}
}

func TestAddBatchCreatesEpicWithChildren(t *testing.T) {
	setupTestDB(t)

	_, _, err := addBatchTool(context.Background(), nil, addBatchArgs{
		Project: "acme",
		Create:  true,
		Tickets: []batchTicket{
			{Title: "release", Body: "epic"},
			{Title: "build", Body: "child", ParentIndex: ptr(0)},
			{Title: "ship", Body: "child", ParentIndex: ptr(0)},
		},
	})
	if err != nil {
		t.Fatalf("addBatchTool: %v", err)
	}

	tickets, err := tix.ListTickets(tix.ListOptions{Project: "acme", ShowAll: true})
	if err != nil {
		t.Fatalf("ListTickets: %v", err)
	}
	if len(tickets) != 3 {
		t.Fatalf("got %d tickets, want 3", len(tickets))
	}
	parent := tickets[0].ID
	for _, child := range tickets[1:] {
		if child.ParentID == nil || *child.ParentID != parent {
			t.Fatalf("ticket %q parent = %v, want %s", child.Title, child.ParentID, parent)
		}
	}
}

func TestAddBatchWiresDependenciesAndExistingEpics(t *testing.T) {
	setupTestDB(t)

	if _, _, err := tix.EnsureProject("acme"); err != nil {
		t.Fatalf("EnsureProject: %v", err)
	}
	epicID, err := tix.Add("existing epic", "b", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	epic := ticketRef(epicID)

	_, _, err = addBatchTool(context.Background(), nil, addBatchArgs{
		Project: "acme",
		Tickets: []batchTicket{
			{Title: "schema", Body: "b", ParentID: &epic},
			{Title: "api", Body: "b", ParentID: &epic, DependsOnIndexes: []int{0}},
		},
	})
	if err != nil {
		t.Fatalf("addBatchTool: %v", err)
	}

	tickets, err := tix.ListTickets(tix.ListOptions{Project: "acme", ParentID: &epicID, ShowAll: true})
	if err != nil {
		t.Fatalf("ListTickets: %v", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("got %d children of the existing epic, want 2", len(tickets))
	}
	api, err := tix.Show(tickets[1].ID)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if api.Status != "blocked" || len(api.DependsOnIDs) != 1 || api.DependsOnIDs[0] != tickets[0].ID {
		t.Fatalf("api = status %q depends_on %v, want blocked on %s", api.Status, api.DependsOnIDs, tickets[0].ID)
	}
}

func TestAddToolsRecordTheSplitOrigin(t *testing.T) {
	setupTestDB(t)

	if _, _, err := tix.EnsureProject("acme"); err != nil {
		t.Fatalf("EnsureProject: %v", err)
	}
	originID, err := tix.Add("big", "b", 2, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	origin := ticketRef(originID)
	ctx := context.Background()

	if _, _, err := addTool(ctx, nil, addArgs{Title: "single piece", Body: "b", Project: "acme", SplitFromID: &origin}); err != nil {
		t.Fatalf("addTool: %v", err)
	}
	if _, _, err := addBatchTool(ctx, nil, addBatchArgs{
		Project: "acme",
		Tickets: []batchTicket{
			{Title: "batch piece", Body: "b", SplitFromID: &origin},
			{Title: "unrelated", Body: "b"},
		},
	}); err != nil {
		t.Fatalf("addBatchTool: %v", err)
	}

	tickets, err := tix.ListTickets(tix.ListOptions{Project: "acme", ShowAll: true})
	if err != nil {
		t.Fatalf("ListTickets: %v", err)
	}
	got := map[string]bool{}
	for _, ticket := range tickets {
		shown, err := tix.Show(ticket.ID)
		if err != nil {
			t.Fatalf("Show: %v", err)
		}
		got[shown.Title] = shown.SplitFromID != nil && *shown.SplitFromID == originID
	}
	want := map[string]bool{"big": false, "single piece": true, "batch piece": true, "unrelated": false}
	for title, split := range want {
		if got[title] != split {
			t.Errorf("%q split from origin = %v, want %v", title, got[title], split)
		}
	}
}

func TestReorderToolSetsWorkOrder(t *testing.T) {
	setupTestDB(t)

	_, _, err := addBatchTool(context.Background(), nil, addBatchArgs{
		Project: "acme",
		Create:  true,
		Tickets: []batchTicket{{Title: "first", Body: "b"}, {Title: "second", Body: "b"}},
	})
	if err != nil {
		t.Fatalf("addBatchTool: %v", err)
	}
	before, err := tix.ListTickets(tix.ListOptions{Project: "acme"})
	if err != nil {
		t.Fatalf("ListTickets: %v", err)
	}

	res, _, err := reorderTool(context.Background(), nil, reorderArgs{IDs: []ticketRef{ticketRef(before[1].ID), ticketRef(before[0].ID)}})
	if err != nil {
		t.Fatalf("reorderTool: %v", err)
	}
	if want := fmt.Sprintf("reordered: %s -> %s", before[1].ID, before[0].ID); resultText(t, res) != want {
		t.Fatalf("reply = %q, want %q", resultText(t, res), want)
	}

	after, err := tix.ListTickets(tix.ListOptions{Project: "acme"})
	if err != nil {
		t.Fatalf("ListTickets: %v", err)
	}
	if after[0].Title != "second" || after[1].Title != "first" {
		t.Fatalf("order = %q, %q; want second, first", after[0].Title, after[1].Title)
	}
}

func TestAddBatchRejectsBadBatchWholesale(t *testing.T) {
	setupTestDB(t)

	for _, tc := range []struct {
		name string
		args addBatchArgs
		want string
	}{
		{
			name: "no tickets",
			args: addBatchArgs{Project: "batch", Create: true},
			want: "tickets is required",
		},
		{
			name: "no project",
			args: addBatchArgs{Tickets: []batchTicket{{Title: "t", Body: "b"}}},
			want: "project is required",
		},
		{
			name: "unknown project",
			args: addBatchArgs{Project: "nope", Tickets: []batchTicket{{Title: "t", Body: "b"}}},
			want: "nope",
		},
		{
			name: "missing title",
			args: addBatchArgs{Project: "batch", Create: true, Tickets: []batchTicket{
				{Title: "ok", Body: "b"},
				{Body: "b"},
			}},
			want: "tickets[1]: ticket title is required [title-required]",
		},
		{
			name: "missing body",
			args: addBatchArgs{Project: "batch", Create: true, Tickets: []batchTicket{
				{Title: "ok", Body: "b"},
				{Title: "no body"},
			}},
			want: "tickets[1]: ticket body is required [body-required]",
		},
		{
			name: "parent is not earlier",
			args: addBatchArgs{Project: "batch", Create: true, Tickets: []batchTicket{
				{Title: "epic", Body: "b", ParentIndex: ptr(0)},
			}},
			want: "parent_index must identify an earlier ticket",
		},
		{
			name: "dependency is not earlier",
			args: addBatchArgs{Project: "batch", Create: true, Tickets: []batchTicket{
				{Title: "a", Body: "b", DependsOnIndexes: []int{1}},
				{Title: "b", Body: "b"},
			}},
			want: "tickets[0]: depends_on_indexes must identify earlier tickets",
		},
		{
			name: "both parent forms",
			args: addBatchArgs{Project: "batch", Create: true, Tickets: []batchTicket{
				{Title: "epic", Body: "b"},
				{Title: "child", Body: "b", ParentIndex: ptr(0), ParentID: refPtr("99")},
			}},
			want: "use either parent_index or parent_id",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := addBatchTool(context.Background(), nil, tc.args)
			if err == nil {
				t.Fatalf("addBatchTool succeeded, want error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}

	// A rejected batch writes nothing at all, not even the valid tickets that
	// preceded the bad one, and never creates the project on the way.
	projects, err := tix.Projects()
	if err != nil {
		t.Fatalf("Projects: %v", err)
	}
	if len(projects) != 0 {
		t.Fatalf("got %d projects, want none created by rejected batches", len(projects))
	}
}

// TestNoToolDeclaresAnOutputSchema guards the saving rather than the shape: an
// output schema sits in every tools/list for the whole session, and it only
// appears because a handler returns a typed result, so a typed result slipping
// back in is easy to miss without checking the wire.
func TestNoToolDeclaresAnOutputSchema(t *testing.T) {
	setupTestDB(t)

	ctx := context.Background()
	clientSession := connect(t, ctx)

	tools, err := clientSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools.Tools) == 0 {
		t.Fatal("tools/list returned no tools")
	}
	for _, tool := range tools.Tools {
		if tool.OutputSchema != nil {
			t.Errorf("tool %s declares an output schema, want none", tool.Name)
		}
		// The input schema is the half that earns its keep: without it a client
		// cannot tell what to pass.
		if tool.InputSchema == nil {
			t.Errorf("tool %s declares no input schema", tool.Name)
		}
	}
}

func TestToolsRenderPlainText(t *testing.T) {
	setupTestDB(t)

	ctx := context.Background()
	res, _, err := addTool(ctx, nil, addArgs{
		Title: "fix login", Body: "it 500s\n\n## Estimate\n20 lines.", Priority: ptr(1), Project: "acme", Create: true,
	})
	if err != nil {
		t.Fatalf("addTool: %v", err)
	}
	// The id has to be readable back out of the text, because it is the only
	// copy now and the other tools need it as an argument.
	if got, want := numbered(t, resultText(t, res)), "1 [P1] fix login (acme)"; got != want {
		t.Errorf("add reply = %q, want %q", got, want)
	}

	res, _, err = addBatchTool(ctx, nil, addBatchArgs{
		Project: "acme",
		Tickets: []batchTicket{{Title: "add tests", Body: "none yet\n\n## Estimate\n20 lines."}},
	})
	if err != nil {
		t.Fatalf("addBatchTool: %v", err)
	}
	if got, want := numbered(t, resultText(t, res)), "created 1 in acme\n2 [P2] add tests"; got != want {
		t.Errorf("add_batch reply = %q, want %q", got, want)
	}

	numberTickets(t)
	res, _, err = showTool(ctx, nil, showArgs{ID: "1"})
	if err != nil {
		t.Fatalf("showTool: %v", err)
	}
	// The detail names the last write as well, so a caller can tell a ticket
	// someone is working on from one an agent abandoned. It is a clock reading,
	// so the expectation comes from what was stored.
	stored, err := tix.Show(legacyID(t, 1))
	if err != nil {
		t.Fatalf("Show(1): %v", err)
	}
	want := fmt.Sprintf("1 [P1] fix login (open, acme, updated %s)\nit 500s\n\n## Estimate\n20 lines.",
		stored.UpdatedAt.UTC().Format(time.RFC3339))
	if got := numbered(t, resultText(t, res)); got != want {
		t.Errorf("show reply = %q, want %q", got, want)
	}

	numberTickets(t)
	closeTicket(t, "2")
	res, _, err = listTool(ctx, nil, listArgs{Project: "acme", All: true})
	if err != nil {
		t.Fatalf("listTool: %v", err)
	}
	// A closed ticket is marked, so an --all listing does not read as a list of
	// open work.
	if got, want := numbered(t, resultText(t, res)), "1 [P1] fix login\nx 2 [P2] add tests"; got != want {
		t.Errorf("list reply = %q, want %q", got, want)
	}

	res, _, err = projectsTool(ctx, nil, struct{}{})
	if err != nil {
		t.Fatalf("projectsTool: %v", err)
	}
	if got, want := numbered(t, resultText(t, res)), "acme done=1 open=1 total=2"; got != want {
		t.Errorf("projects reply = %q, want %q", got, want)
	}
}

func TestNoteToolAppendsAndShowPrintsIt(t *testing.T) {
	setupTestDB(t)

	ctx := context.Background()
	if _, _, err := addTool(ctx, nil, addArgs{Title: "fix login", Body: "it 500s", Project: "acme", Create: true}); err != nil {
		t.Fatalf("addTool: %v", err)
	}

	numberTickets(t)
	tests := []struct {
		name    string
		args    noteArgs
		want    string
		wantErr bool
	}{
		{"appends a note", noteArgs{ID: "1", Body: "blocked on lease; next: retry"}, "noted " + legacyID(t, 1), false},
		{"rejects an empty note", noteArgs{ID: "1"}, "", true},
		{"rejects a missing ticket", noteArgs{ID: "99", Body: "x"}, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, _, err := noteTool(ctx, nil, tt.args)
			if (err != nil) != tt.wantErr {
				t.Fatalf("noteTool error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && resultText(t, res) != tt.want {
				t.Errorf("note reply = %q, want %q", resultText(t, res), tt.want)
			}
		})
	}

	res, _, err := showTool(ctx, nil, showArgs{ID: "1"})
	if err != nil {
		t.Fatalf("showTool: %v", err)
	}
	if got := resultText(t, res); !strings.Contains(got, "\nnotes:\n") || !strings.HasSuffix(got, " blocked on lease; next: retry") {
		t.Errorf("show reply = %q, want it to end with the note", got)
	}
}

// TestAddRejectsIncompleteTickets covers the validation addTool does before it
// writes anything: a ticket missing one of these is one nobody can act on
// later, and a project nobody created is where a ticket goes to be lost.
func TestAddRejectsIncompleteTickets(t *testing.T) {
	setupTestDB(t)

	for _, tc := range []struct {
		name string
		args addArgs
		want string
	}{
		{
			name: "no title",
			args: addArgs{Body: "b", Project: "acme", Create: true},
			want: "ticket title is required [title-required]",
		},
		{
			name: "no body",
			args: addArgs{Title: "t", Project: "acme", Create: true},
			want: "ticket body is required [body-required]",
		},
		{
			name: "no project",
			args: addArgs{Title: "t", Body: "b"},
			want: "project is required",
		},
		{
			name: "unknown project",
			args: addArgs{Title: "t", Body: "b", Project: "nope"},
			want: "nope",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := addTool(context.Background(), nil, tc.args)
			if err == nil {
				t.Fatalf("addTool succeeded, want error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}

	// A rejected add writes nothing, and never creates the project on the way.
	projects, err := tix.Projects()
	if err != nil {
		t.Fatalf("Projects: %v", err)
	}
	if len(projects) != 0 {
		t.Fatalf("got %d projects, want none created by rejected adds", len(projects))
	}
}

func TestListFiltersAndLimits(t *testing.T) {
	setupTestDB(t)

	ctx := context.Background()
	for _, ticket := range []struct {
		title    string
		priority int
	}{{"urgent", 0}, {"normal", 2}, {"later", 4}} {
		if _, _, err := addTool(ctx, nil, addArgs{
			Title: ticket.title, Body: "b", Priority: ptr(ticket.priority), Project: "acme", Create: true,
		}); err != nil {
			t.Fatalf("addTool(%q): %v", ticket.title, err)
		}
	}
	numberTickets(t)
	closeTicket(t, "2")

	for _, tc := range []struct {
		name string
		args listArgs
		want string
	}{
		{
			name: "open only by default",
			args: listArgs{Project: "acme"},
			want: "1 [P0] urgent\n3 [P4] later",
		},
		{
			name: "status filter",
			args: listArgs{Project: "acme", All: true, Status: "done"},
			want: "x 2 [P2] normal",
		},
		{
			name: "priority filter",
			args: listArgs{Project: "acme", Priority: ptr(4)},
			want: "3 [P4] later",
		},
		{
			name: "limit",
			args: listArgs{Project: "acme", Limit: 1},
			want: "1 [P0] urgent",
		},
		{
			name: "filter matching nothing still says so",
			args: listArgs{Project: "acme", Priority: ptr(5)},
			want: "no tickets",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := listTool(ctx, nil, tc.args)
			if err != nil {
				t.Fatalf("listTool: %v", err)
			}
			if got := numbered(t, resultText(t, res)); got != tc.want {
				t.Errorf("list reply = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSearchToolFindsTicketsInAnyStatus covers what a client calls before
// filing: a ticket that already covers the work has to turn up whether it is
// open or long since closed.
func TestSearchToolFindsTicketsInAnyStatus(t *testing.T) {
	setupTestDB(t)

	ctx := context.Background()
	if _, _, err := addBatchTool(ctx, nil, addBatchArgs{
		Project: "acme",
		Create:  true,
		Tickets: []batchTicket{
			{Title: "add tix search", Body: "LIKE across title and body", Priority: ptr(1)},
			{Title: "ship the dashboard", Body: "cross-repo search page", Priority: ptr(2)},
			{Title: "unrelated", Body: "nothing to see", Priority: ptr(3)},
		},
	}); err != nil {
		t.Fatalf("addBatchTool: %v", err)
	}
	numberTickets(t)
	closeTicket(t, "2")

	for _, tc := range []struct {
		name string
		args searchArgs
		want string
	}{
		{
			// The closed ticket is the point: it says the work already happened.
			name: "title and body, every status",
			args: searchArgs{Project: "acme", Query: "search"},
			want: "1 [P1] add tix search\nx 2 [P2] ship the dashboard",
		},
		{
			name: "narrowed by status",
			args: searchArgs{Project: "acme", Query: "search", Status: "open"},
			want: "1 [P1] add tix search",
		},
		{
			name: "narrowed by priority and limit",
			args: searchArgs{Project: "acme", Query: "search", Priority: ptr(2), Limit: 1},
			want: "x 2 [P2] ship the dashboard",
		},
		{
			name: "nothing found names the term",
			args: searchArgs{Project: "acme", Query: "deploy"},
			want: `no tickets matching "deploy"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := searchTool(ctx, nil, tc.args)
			if err != nil {
				t.Fatalf("searchTool: %v", err)
			}
			if got := numbered(t, resultText(t, res)); got != tc.want {
				t.Errorf("search reply = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestToolsRejectBadArguments(t *testing.T) {
	setupTestDB(t)

	ctx := context.Background()
	if _, _, err := addTool(ctx, nil, addArgs{
		Title: "t", Body: "b", Project: "acme", Create: true,
	}); err != nil {
		t.Fatalf("addTool: %v", err)
	}
	numberTickets(t)

	for _, tc := range []struct {
		name string
		call func() error
		want string
	}{
		{
			name: "list with no project",
			call: func() error { _, _, err := listTool(ctx, nil, listArgs{}); return err },
			want: "project is required",
		},
		{
			// A negative limit is caught here rather than passed down, where it
			// would silently mean something else.
			name: "list with a negative limit",
			call: func() error {
				_, _, err := listTool(ctx, nil, listArgs{Project: "acme", Limit: -1})
				return err
			},
			want: "limit must be >= 0",
		},
		{
			name: "search with no project",
			call: func() error { _, _, err := searchTool(ctx, nil, searchArgs{Query: "x"}); return err },
			want: "project is required",
		},
		{
			// A blank query would match every ticket in the project, which is
			// tix_list wearing a different name and not what the caller asked.
			name: "search with a blank query",
			call: func() error {
				_, _, err := searchTool(ctx, nil, searchArgs{Project: "acme", Query: " "})
				return err
			},
			want: "query is required",
		},
		{
			name: "search with a negative limit",
			call: func() error {
				_, _, err := searchTool(ctx, nil, searchArgs{Project: "acme", Query: "x", Limit: -1})
				return err
			},
			want: "limit must be >= 0",
		},
		{
			name: "show an id that does not exist",
			call: func() error { _, _, err := showTool(ctx, nil, showArgs{ID: "404"}); return err },
			want: "no such ticket: 404",
		},
		{
			name: "edit an id that does not exist",
			call: func() error {
				title := "new"
				_, _, err := editTool(ctx, nil, editArgs{ID: "404", Title: &title})
				return err
			},
			want: "404",
		},
		{
			// An edit naming no field at all is a call that meant to change
			// something, so it is an error rather than a no-op reply.
			name: "edit with no fields",
			call: func() error { _, _, err := editTool(ctx, nil, editArgs{ID: "1"}); return err },
			want: "no fields to update",
		},
		{
			name: "edit into a project that does not exist",
			call: func() error {
				project := "nope"
				_, _, err := editTool(ctx, nil, editArgs{ID: "1", Project: &project})
				return err
			},
			want: "nope",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil {
				t.Fatalf("call succeeded, want error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

// TestEmptyRepliesSaySo covers the case where a blank text block would read as
// a call that failed rather than one that found nothing.
func TestEmptyRepliesSaySo(t *testing.T) {
	setupTestDB(t)

	ctx := context.Background()
	res, _, err := projectsTool(ctx, nil, struct{}{})
	if err != nil {
		t.Fatalf("projectsTool: %v", err)
	}
	if got, want := resultText(t, res), "no projects"; got != want {
		t.Errorf("projects reply with no projects = %q, want %q", got, want)
	}

	if _, err := tix.CreateProject(tix.Project{Name: "empty"}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	res, _, err = listTool(ctx, nil, listArgs{Project: "empty"})
	if err != nil {
		t.Fatalf("listTool: %v", err)
	}
	if got, want := resultText(t, res), "no tickets"; got != want {
		t.Errorf("list reply with no tickets = %q, want %q", got, want)
	}
}

func TestAddRepliesCarryWarnings(t *testing.T) {
	warnRule := tix.Rule{ID: "test-warning", Field: "body", Description: "d", Severity: "warning"}
	warn := func(title, body string) []*tix.RuleError {
		if strings.Contains(body, "long") {
			return []*tix.RuleError{{Rule: warnRule, Msg: "body is long"}}
		}
		return nil
	}

	tests := []struct {
		name       string
		call       func(t *testing.T) string
		want       []string
		wantAbsent string
	}{
		{
			name: "add with warning",
			call: func(t *testing.T) string {
				res, _, err := addTicket(context.Background(), nil, addArgs{Title: "t", Body: "long body", Project: "acme", Create: true}, warn)
				if err != nil {
					t.Fatalf("addTicket: %v", err)
				}
				return resultText(t, res)
			},
			want: []string{"t (acme)", "warning: body is long [test-warning]"},
		},
		{
			name: "add without warning",
			call: func(t *testing.T) string {
				res, _, err := addTicket(context.Background(), nil, addArgs{Title: "t", Body: "short", Project: "acme", Create: true}, warn)
				if err != nil {
					t.Fatalf("addTicket: %v", err)
				}
				return resultText(t, res)
			},
			want:       []string{"t (acme)"},
			wantAbsent: "warning",
		},
		{
			name: "batch names the ticket index",
			call: func(t *testing.T) string {
				res, _, err := addTicketBatch(context.Background(), nil, addBatchArgs{
					Project: "acme", Create: true,
					Tickets: []batchTicket{{Title: "a", Body: "short"}, {Title: "b", Body: "long body"}},
				}, warn)
				if err != nil {
					t.Fatalf("addTicketBatch: %v", err)
				}
				return resultText(t, res)
			},
			want: []string{"created 2 in acme", "tickets[1]: warning: body is long [test-warning]"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupTestDB(t)
			text := tc.call(t)
			for _, w := range tc.want {
				if !strings.Contains(text, w) {
					t.Errorf("reply %q lacks %q", text, w)
				}
			}
			if tc.wantAbsent != "" && strings.Contains(text, tc.wantAbsent) {
				t.Errorf("reply %q contains %q", text, tc.wantAbsent)
			}
			if tickets, err := tix.ListTickets(tix.ListOptions{Project: "acme", ShowAll: true}); err != nil || len(tickets) == 0 {
				t.Errorf("ticket was not filed: %v, %v", tickets, err)
			}
		})
	}
}

func TestWarningsDoNotBypassErrorRules(t *testing.T) {
	setupTestDB(t)
	warn := func(title, body string) []*tix.RuleError {
		t.Error("warn called for a draft that fails an error rule")
		return nil
	}
	_, _, err := addTicket(context.Background(), nil, addArgs{Title: "", Body: "b", Project: "acme", Create: true}, warn)
	if err == nil || !strings.Contains(err.Error(), "title-required") {
		t.Fatalf("err = %v, want title-required", err)
	}
}

func TestEditToolRefusesDone(t *testing.T) {
	tests := []struct {
		name  string
		claim bool
		want  string
	}{
		{"open ticket", false, "open"},
		{"claimed ticket", true, "in_progress"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestDB(t)
			ctx := context.Background()
			if _, _, err := tix.EnsureProject("acme"); err != nil {
				t.Fatalf("EnsureProject: %v", err)
			}
			id, err := tix.Add("fix login", "body", 1, "acme", nil)
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			if tt.claim {
				if _, err := tix.Claim(id); err != nil {
					t.Fatalf("Claim: %v", err)
				}
			}

			res, err := connect(t, ctx).CallTool(ctx, &mcpsdk.CallToolParams{
				Name:      "tix_edit",
				Arguments: map[string]any{"id": id, "status": "done", "title": "renamed"},
			})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if !res.IsError {
				t.Fatalf("tix_edit moved the ticket to done: %s", resultText(t, res))
			}
			if got := resultText(t, res); !strings.Contains(got, "tix done") {
				t.Errorf("error = %q, want it to name `tix done`", got)
			}
			ticket, err := tix.Show(id)
			if err != nil {
				t.Fatalf("Show: %v", err)
			}
			if ticket.Status != tt.want || ticket.Title != "fix login" {
				t.Fatalf("ticket = %q %q, want it unchanged as %q %q", ticket.Status, ticket.Title, tt.want, "fix login")
			}
		})
	}
}

// closeTicket marks a ticket done as setup, past the gates edit cannot skip.
func closeTicket(t *testing.T, ref string) {
	t.Helper()
	id, err := tix.ResolveRef(ref)
	if err != nil {
		t.Fatalf("ResolveRef %s: %v", ref, err)
	}
	if err := tix.Done(id); err != nil {
		t.Fatalf("Done %s: %v", ref, err)
	}
}
