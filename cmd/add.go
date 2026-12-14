package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/waygatetech/tix/internal/tix"
)

var project string
var priority int
var body string
var bodyFile string
var createProject bool
var parentRef string
var splitFromRef string
var dependsOnRefs []string
var estimateLines int
var addDryRun bool

var addCmd = &cobra.Command{
	Use:               "add",
	Short:             "Add a ticket to the list",
	Long:              "Add a ticket to the list.\n\n" + tix.SizingSummary(),
	PersistentPreRunE: initDB,
	RunE: func(cmd *cobra.Command, args []string) error {
		if body != "" && bodyFile != "" {
			return errors.New("use either --body or --body-file, not both")
		}
		if bodyFile != "" {
			data, err := os.ReadFile(bodyFile)
			if err != nil {
				return fmt.Errorf("read body file failed: %w", err)
			}
			body = string(data)
		}
		title := strings.Join(args, " ")
		if err := tix.CheckDraft(title, body); err != nil {
			return err
		}
		if err := tix.CheckSizing(body); err != nil {
			return reportSizingError(cmd.ErrOrStderr(), err)
		}
		printWarnings(cmd.ErrOrStderr(), tix.CheckDraftWarnings(title, body))

		if addDryRun && createProject {
			return errors.New("--dry-run cannot be combined with --create")
		}

		project, err := projectScope()
		if err != nil {
			return err
		}

		if createProject {
			resolved, created, err := tix.EnsureProject(project)
			if err != nil {
				return err
			}
			if created && !jsonOutput {
				fmt.Printf("created project %s\n", resolved)
			}
			project = resolved
		}

		var parentID *string
		if parentRef != "" {
			id, err := tix.ResolveRef(parentRef)
			if err != nil {
				return err
			}
			parentID = &id
		}
		var splitFromID *string
		if splitFromRef != "" {
			id, err := tix.ResolveRef(splitFromRef)
			if err != nil {
				return err
			}
			splitFromID = &id
		}
		dependsOnIDs, err := resolveRefs(dependsOnRefs)
		if err != nil {
			return err
		}

		var estimatedLines *int
		if cmd.Flags().Changed("estimate") {
			estimatedLines = &estimateLines
		}

		if addDryRun {
			ticket, err := tix.NewTicketEstimated(title, body, priority, project, parentID, splitFromID, estimatedLines, dependsOnIDs...)
			if err != nil {
				return fmt.Errorf("add failed: %w", err)
			}
			if jsonOutput {
				return printJSON(ticket, compactOutput, fieldsOutput)
			}
			return nil
		}

		id, err := tix.AddEstimated(title, body, priority, project, parentID, splitFromID, estimatedLines, dependsOnIDs...)
		if err != nil {
			return fmt.Errorf("add failed: %w", err)
		}
		if jsonOutput {
			ticket, err := tix.Show(id)
			if err != nil {
				return err
			}
			return printJSON(ticket, compactOutput, fieldsOutput)
		}
		prefix, err := tix.PrefixFor(project)
		if err != nil {
			return err
		}
		shorts, err := tix.ShortIDMap()
		if err != nil {
			return err
		}
		fmt.Printf("%s [P%d] %s\n", tix.FormatID(prefix, id, shorts), priority, title)
		return nil
	},
}

// reportSizingError prints the machine-readable rejection as JSON on stderr
// when --json is set, and returns err so the command still fails. Without
// --json the returned error carries the same facts as text.
func reportSizingError(w io.Writer, err error) error {
	var sizing *tix.SizingError
	if jsonOutput && errors.As(err, &sizing) {
		payload, jsonErr := sizing.JSON()
		if jsonErr != nil {
			return fmt.Errorf("reporting sizing error: %w", jsonErr)
		}
		fmt.Fprintln(w, payload)
	}
	return err
}

// printWarnings reports draft warnings without failing the add.
func printWarnings(w io.Writer, warnings []*tix.RuleError) {
	for _, warning := range warnings {
		fmt.Fprintf(w, "warning: %s\n", warning.Error())
	}
}

func init() {
	addCmd.Flags().StringVar(&project, "project", "", "project name (default: the project registered for this directory)")
	addCmd.Flags().BoolVar(&createProject, "create", false, "create the project if it does not exist yet")
	addCmd.Flags().StringVarP(&body, "body", "b", "", "ticket body")
	addCmd.Flags().StringVar(&bodyFile, "body-file", "", "read ticket body from file")
	addCmd.Flags().IntVarP(&priority, "priority", "p", 2, "ticket priority")
	addCmd.Flags().StringVar(&parentRef, "parent", "", "parent ticket to group this one under (epic)")
	addCmd.Flags().StringVar(&splitFromRef, "split-from", "", "ticket this one was split off from (same project)")
	addCmd.Flags().IntVar(&estimateLines, "estimate", 0, "estimated lines this ticket will change, tests included")
	addCmd.Flags().StringSliceVar(&dependsOnRefs, "depends-on", nil, "ticket this one depends on; repeat or comma-separate for more")
	addCmd.Flags().BoolVar(&addDryRun, "dry-run", false, "run every check and write nothing; exit non-zero if the add would fail")
	addCmd.Flags().BoolVar(&jsonOutput, "json", false, "output the created ticket as JSON (with --dry-run, the ticket that would be created)")
	addCmd.Flags().BoolVar(&compactOutput, "compact", false, "minify JSON output")
	addCmd.Flags().StringVar(&fieldsOutput, "fields", "", "comma-separated JSON fields to include")
	rootCmd.AddCommand(addCmd)
}
