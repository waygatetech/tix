package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/waygatetech/tix/internal/tix"
)

var addBatchFile string
var addBatchDryRun bool

// batchRef is a ticket reference in a batch file. Like the MCP tools, it
// accepts a JSON string ("tb-12") or a bare integer (12).
type batchRef string

func (r *batchRef) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*r = batchRef(s)
		return nil
	}
	var n int64
	if err := json.Unmarshal(data, &n); err != nil {
		return fmt.Errorf("ticket id must be a string or an integer, got %s", data)
	}
	*r = batchRef(strconv.FormatInt(n, 10))
	return nil
}

// batchTicket and batchInput mirror the tix_add_batch MCP tool, so the same
// payload works in both places.
type batchTicket struct {
	Title            string     `json:"title"`
	Body             string     `json:"body"`
	Priority         *int       `json:"priority"`
	ParentIndex      *int       `json:"parent_index"`
	ParentID         *batchRef  `json:"parent_id"`
	DependsOnIndexes []int      `json:"depends_on_indexes"`
	DependsOnIDs     []batchRef `json:"depends_on_ids"`
	SplitFromID      *batchRef  `json:"split_from_id"`
	EstimatedLines   *int       `json:"estimated_lines"`
}

type batchInput struct {
	Project string        `json:"project"`
	Create  bool          `json:"create"`
	Tickets []batchTicket `json:"tickets"`
}

var addBatchCmd = &cobra.Command{
	Use:   "add-batch",
	Short: "Add several tickets from a JSON file, all or nothing",
	Long: "Add several tickets in one call. The input is JSON in the same shape as the " +
		"tix_add_batch MCP tool: {\"project\": ..., \"create\": ..., \"tickets\": [...]}, where " +
		"each ticket has title, body, and optionally priority, estimated_lines, parent_index, " +
		"parent_id, depends_on_indexes, depends_on_ids, and split_from_id. Indexes are " +
		"zero-based and must point at an earlier ticket in the batch.\n\n" +
		"Every ticket is checked before any is written, and a batch with a failing ticket is " +
		"rejected whole. Read from --file, or from stdin when --file is omitted or \"-\". " +
		"--project overrides the project in the input.\n\n" + tix.SizingSummary(),
	Args:              cobra.NoArgs,
	PersistentPreRunE: initDB,
	RunE: func(cmd *cobra.Command, args []string) error {
		input, err := readBatchInput(cmd.InOrStdin(), addBatchFile)
		if err != nil {
			return err
		}
		if strings.TrimSpace(project) != "" {
			input.Project = project
		}
		if createProject {
			input.Create = true
		}
		if addBatchDryRun && input.Create {
			return errors.New("--dry-run cannot be combined with create")
		}
		warnings, err := validateBatch(input.Tickets)
		if err != nil {
			return reportBatchSizingError(cmd.ErrOrStderr(), err)
		}
		printWarnings(cmd.ErrOrStderr(), warnings)

		if addBatchDryRun {
			return nil
		}
		return createBatch(input)
	},
}

// readBatchInput decodes the batch from path, or from stdin when path is empty
// or "-". Unknown fields are rejected so a misspelled key is not silently
// dropped.
func readBatchInput(stdin io.Reader, path string) (batchInput, error) {
	var data []byte
	var err error
	if path == "" || path == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return batchInput{}, fmt.Errorf("reading batch input: %w", err)
	}
	var input batchInput
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		return batchInput{}, fmt.Errorf("decoding batch input: %w", err)
	}
	if len(input.Tickets) == 0 {
		return batchInput{}, errors.New("tickets is required and must not be empty")
	}
	return input, nil
}

// validateBatch checks every ticket before anything is written and returns the
// draft warnings. A sizing failure is a *tix.BatchSizingError listing every
// ticket that is too big.
func validateBatch(tickets []batchTicket) ([]*tix.RuleError, error) {
	var warnings []*tix.RuleError
	titles := make([]string, len(tickets))
	bodies := make([]string, len(tickets))
	for i, ticket := range tickets {
		titles[i], bodies[i] = ticket.Title, ticket.Body
		if err := tix.CheckDraft(ticket.Title, ticket.Body); err != nil {
			return nil, fmt.Errorf("tickets[%d]: %w", i, err)
		}
		warnings = append(warnings, tix.CheckDraftWarnings(ticket.Title, ticket.Body)...)
		if ticket.ParentIndex != nil && (*ticket.ParentIndex < 0 || *ticket.ParentIndex >= i) {
			return nil, fmt.Errorf("tickets[%d]: parent_index must identify an earlier ticket in the batch", i)
		}
		if ticket.ParentIndex != nil && ticket.ParentID != nil {
			return nil, fmt.Errorf("tickets[%d]: use either parent_index or parent_id, not both", i)
		}
		for _, dep := range ticket.DependsOnIndexes {
			if dep < 0 || dep >= i {
				return nil, fmt.Errorf("tickets[%d]: depends_on_indexes must identify earlier tickets in the batch", i)
			}
		}
	}
	if err := tix.CheckBatchSizing(titles, bodies); err != nil {
		return nil, err
	}
	return warnings, nil
}

// createBatch writes the tickets in order. validateBatch has already run, so a
// failure here is a database or reference problem; the error names what did
// land so the caller can add the rest without duplicating tickets.
func createBatch(input batchInput) error {
	projectName := input.Project
	if strings.TrimSpace(projectName) == "" {
		scoped, err := projectScope()
		if err != nil {
			return err
		}
		projectName = scoped
	}
	if input.Create {
		resolved, created, err := tix.EnsureProject(projectName)
		if err != nil {
			return err
		}
		if created && !jsonOutput {
			fmt.Printf("created project %s\n", resolved)
		}
		projectName = resolved
	} else {
		resolved, err := tix.ResolveProject(projectName)
		if err != nil {
			return err
		}
		projectName = resolved
	}

	ids := make([]string, 0, len(input.Tickets))
	for i, ticket := range input.Tickets {
		id, err := addBatchTicket(ticket, projectName, ids)
		if err != nil {
			return fmt.Errorf("tickets[%d] failed (%d of %d already created: %s): %w",
				i, len(ids), len(input.Tickets), strings.Join(ids, ", "), err)
		}
		ids = append(ids, id)
	}
	return printBatchResult(ids, projectName)
}

// addBatchTicket resolves one ticket's references, using ids for the indexes of
// earlier tickets in the batch, and adds it.
func addBatchTicket(ticket batchTicket, projectName string, ids []string) (string, error) {
	parentID, err := resolveBatchRefPtr(ticket.ParentID)
	if err != nil {
		return "", fmt.Errorf("parent_id: %w", err)
	}
	if ticket.ParentIndex != nil {
		parent := ids[*ticket.ParentIndex]
		parentID = &parent
	}
	dependsOn := make([]string, 0, len(ticket.DependsOnIDs)+len(ticket.DependsOnIndexes))
	for _, ref := range ticket.DependsOnIDs {
		id, err := tix.ResolveRef(string(ref))
		if err != nil {
			return "", fmt.Errorf("depends_on_ids: %w", err)
		}
		dependsOn = append(dependsOn, id)
	}
	for _, dep := range ticket.DependsOnIndexes {
		dependsOn = append(dependsOn, ids[dep])
	}
	splitFrom, err := resolveBatchRefPtr(ticket.SplitFromID)
	if err != nil {
		return "", fmt.Errorf("split_from_id: %w", err)
	}
	return tix.AddEstimated(ticket.Title, ticket.Body, batchPriority(ticket.Priority), projectName, parentID, splitFrom, ticket.EstimatedLines, dependsOn...)
}

func resolveBatchRefPtr(ref *batchRef) (*string, error) {
	if ref == nil {
		return nil, nil
	}
	id, err := tix.ResolveRef(string(*ref))
	if err != nil {
		return nil, err
	}
	return &id, nil
}

// batchPriority defaults a missing priority and clamps an out-of-range one, the
// way the MCP tools do, so one odd number does not reject a whole batch.
func batchPriority(priority *int) int {
	if priority == nil || *priority < 0 || *priority > 5 {
		return 2
	}
	return *priority
}

func printBatchResult(ids []string, projectName string) error {
	if jsonOutput {
		tickets := make([]tix.Ticket, 0, len(ids))
		for _, id := range ids {
			ticket, err := tix.Show(id)
			if err != nil {
				return err
			}
			tickets = append(tickets, ticket)
		}
		return printJSON(tickets, compactOutput, fieldsOutput)
	}
	prefix, err := tix.PrefixFor(projectName)
	if err != nil {
		return err
	}
	shorts, err := tix.ShortIDMap()
	if err != nil {
		return err
	}
	fmt.Printf("created %d in %s\n", len(ids), projectName)
	for _, id := range ids {
		ticket, err := tix.Show(id)
		if err != nil {
			return err
		}
		fmt.Printf("%s [P%d] %s\n", tix.FormatID(prefix, id, shorts), ticket.Priority, ticket.Title)
	}
	return nil
}

// reportBatchSizingError prints the machine-readable rejection as JSON on
// stderr when --json is set, and returns err so the command still fails.
func reportBatchSizingError(w io.Writer, err error) error {
	var batch *tix.BatchSizingError
	if jsonOutput && errors.As(err, &batch) {
		payload, jsonErr := batch.JSON()
		if jsonErr != nil {
			return fmt.Errorf("reporting sizing error: %w", jsonErr)
		}
		fmt.Fprintln(w, payload)
	}
	return err
}

func init() {
	addBatchCmd.Flags().StringVar(&addBatchFile, "file", "", "read the batch from this JSON file (default: stdin)")
	addBatchCmd.Flags().StringVar(&project, "project", "", "project name, overriding the one in the input")
	addBatchCmd.Flags().BoolVar(&createProject, "create", false, "create the project if it does not exist yet")
	addBatchCmd.Flags().BoolVar(&addBatchDryRun, "dry-run", false, "run every check and write nothing; exit non-zero if the batch would be rejected")
	addBatchCmd.Flags().BoolVar(&jsonOutput, "json", false, "output the created tickets as JSON")
	addBatchCmd.Flags().BoolVar(&compactOutput, "compact", false, "minify JSON output")
	addBatchCmd.Flags().StringVar(&fieldsOutput, "fields", "", "comma-separated JSON fields to include")
	rootCmd.AddCommand(addBatchCmd)
}
