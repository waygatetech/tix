package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

const (
	tixWorkflowStart = "<!-- tix-workflow:start -->"
	tixWorkflowEnd   = "<!-- tix-workflow:end -->"
)

var agentDBPath string

var initAgentCmd = &cobra.Command{
	Use:   "init-agent PROJECT",
	Short: "Add Tix workflow guidance to agent files",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		root, err := agentRoot()
		if err != nil {
			return err
		}
		files := []string{filepath.Join(root, "AGENTS.md"), filepath.Join(root, "CLAUDE.md")}
		section := tixWorkflowSection(args[0], agentDBPath)

		for _, path := range files {
			status, err := appendTixWorkflow(path, section)
			if err != nil {
				return err
			}
			fmt.Printf("%s %s\n", status, path)
		}
		return nil
	},
}

func init() {
	initAgentCmd.Flags().StringVar(&agentDBPath, "db", ".tix/tix.db", "database path to use in generated guidance")
	rootCmd.AddCommand(initAgentCmd)
}

func agentRoot() (string, error) {
	if output, err := exec.Command("git", "rev-parse", "--show-toplevel").Output(); err == nil {
		root := strings.TrimSpace(string(output))
		if root != "" {
			return root, nil
		}
	}

	workingDir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("find current directory failed: %w", err)
	}
	return workingDir, nil
}

func tixWorkflowSection(project, dbPath string) string {
	return fmt.Sprintf(`%s
## Tix Workflow

Use `+"`TIX_DB=%s tix`"+`.

- Start work with `+"`tix claim-next --project %s`"+`.
- Scope it: see in-flight work with `+"`tix leases --project %s`"+` and the registry with `+"`tix concepts --project %s`"+`.
- Write `+"`plans/<key>-ID.md`"+` (concepts, new_concepts, paths) and index it with `+"`tix plan ID`"+`; exit 3 means it awaits a human `+"`tix approve ID`"+`.
- Change only files the plan's paths cover; `+"`tix check ID`"+` lists violations.
- Fetch full details only when needed with `+"`tix show ID`"+`.
- List narrow backlogs with `+"`tix list --project %s --status open --limit 10`"+`.
- Epics are one level deep: a child cannot be an epic. To split a top-level ticket, it becomes the epic: add the pieces with `+"`--parent`"+` set to it, and it closes with its last child.
- To split a child, it does not become an epic. Once the split plan is approved, add the new tickets with `+"`--parent`"+` set to the existing epic, as its siblings. Point each body at the split plan and never set `+"`epic:`"+` to the split ticket. Do not make siblings depend on it. Also pass `+"`--split-from`"+` set to the split ticket on every new piece (a top-level split too, alongside `+"`--parent`"+`), so tix records where each piece came from. Merge the plan, then run `+"`tix done`"+` on the split ticket so its leases release.
- Check for one that already exists with `+"`tix search --project %s TERM`"+` before filing.
- Add follow-up tickets with `+"`tix add --project %s --body-file PATH --priority N TITLE`"+`.
- After verification, close work with `+"`tix done ID`"+` (run `+"`tix check ID`"+` first unless a done hook does).
- Stopping without done? Leave a handoff with `+"`tix note ID TEXT`"+`: what was done, decided and by whom, what's next, files touched.
- Use the project name `+"`%s`"+` verbatim: an unknown `+"`--project`"+` is rejected, and a new project needs `+"`tix projects add NAME`"+` or `+"`--create`"+`.
- Read the plain text output: it is shorter than JSON for every command. Add `+"`--json`"+` (with `+"`--compact`"+`/`+"`--fields`"+`) only when a program parses the result.

%s
`, tixWorkflowStart, dbPath, project, project, project, project, project, project, project, tixWorkflowEnd)
}

func appendTixWorkflow(path, section string) (string, error) {
	data, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("read %s failed: %w", path, err)
	}
	if strings.Contains(string(data), tixWorkflowStart) {
		return "unchanged", nil
	}

	content := strings.TrimRight(string(data), "\n")
	if content != "" {
		content += "\n\n"
	}
	content += section

	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return "", fmt.Errorf("write %s failed: %w", path, err)
	}
	if existed {
		return "updated", nil
	}
	return "created", nil
}
