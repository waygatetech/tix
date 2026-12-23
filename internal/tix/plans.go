package tix

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Plans live in the repo at plans/<key>-<id>.md and are canonical there. tix
// keeps only the parsed frontmatter, re-read on every `tix plan`, so features
// that need a ticket's concepts or paths can answer without the checkout.

// Plan is a plan file's frontmatter plus where it was read from.
type Plan struct {
	Path             string     `json:"path" yaml:"-"`
	Ticket           string     `json:"ticket" yaml:"ticket"`
	Concepts         []string   `json:"concepts" yaml:"concepts"`
	NewConcepts      []string   `json:"new_concepts" yaml:"new_concepts"`
	Paths            []string   `json:"paths" yaml:"paths"`
	ContractsChanged []string   `json:"contracts_changed" yaml:"contracts_changed"`
	Decisions        []Decision `json:"decisions" yaml:"decisions"`
	// Acceptance lists observable, testable statements of what done means.
	// Tier 1+ plans must have at least one.
	Acceptance []string `json:"acceptance" yaml:"acceptance"`
	// Epic names an approved plan whose envelope this plan works inside. The
	// plan hook receives that plan's frontmatter in its place.
	Epic string `json:"epic,omitempty" yaml:"epic"`
	// Review is the plan hook's ruling, set by tix rather than the file.
	Review *Review `json:"review,omitempty" yaml:"-"`
	// Extra holds frontmatter keys tix does not own. Hooks receive them; the
	// cached plan does not keep them.
	Extra map[string]any `json:"-" yaml:"-"`
}

// planKeys are the frontmatter keys tix owns and validates.
var planKeys = map[string]bool{
	"ticket": true, "concepts": true, "new_concepts": true, "paths": true,
	"contracts_changed": true, "decisions": true, "acceptance": true,
	"epic": true,
}

// hookInput is the plan as hooks see it: its JSON plus extension keys, with
// tix's own fields winning any collision.
func hookInput(plan Plan) (map[string]any, error) {
	encoded, err := json.Marshal(plan)
	if err != nil {
		return nil, fmt.Errorf("encoding plan for hook: %w", err)
	}
	input := map[string]any{}
	for k, v := range plan.Extra {
		input[k] = v
	}
	if err := json.Unmarshal(encoded, &input); err != nil {
		return nil, fmt.Errorf("decoding plan for hook: %w", err)
	}
	return input, nil
}

// Review states. A tier 0 plan has neither: it proceeds without a ruling.
const (
	ReviewAwaiting = "awaiting_review"
	ReviewApproved = "approved"
)

// ErrAwaitingReview reports a plan a human must rule on before work can pass.
var ErrAwaitingReview = errors.New("plan awaits review")

// Review is the tier a plan hook assigned and whether a human has ruled on it.
// Tier policy belongs to the hook; tix only records it and blocks on tier 1+.
type Review struct {
	Tier   int    `json:"tier"`
	Reason string `json:"reason,omitempty"`
	State  string `json:"state,omitempty"`
	// InheritedFrom is the epic whose approval a tier 0 plan rides on, so
	// stats can tell skipped reviews from plans that never needed one.
	InheritedFrom string `json:"inherited_from,omitempty"`
	// Hooked records that a plan hook assigned the tier, so a changed plan is
	// not re-tiered without one.
	Hooked bool `json:"hooked,omitempty"`
	// Hash is the approvalHash of what was indexed, so a ruling holds only for
	// that content. Plans indexed before content was hashed have none.
	Hash string `json:"hash,omitempty"`
	// ApprovedBy is the OS user that ran tix approve. Actor is whatever the
	// caller reported about itself and is not verified.
	ApprovedBy string `json:"approved_by,omitempty"`
	ApprovedAt string `json:"approved_at,omitempty"`
	Actor      string `json:"actor,omitempty"`
	// Triggers are the plan hook's reasons for the tier.
	Triggers []Trigger `json:"triggers,omitempty"`
}

// Trigger classes: complexity is about the size of the design, judgment is a
// question only a human can answer.
const (
	ClassComplexity = "complexity"
	ClassJudgment   = "judgment"
)

// Trigger is one reason a plan hook gave for its tier.
type Trigger struct {
	Code  string `json:"code"`
	Class string `json:"class"`
}

// Decision is a choice the plan leaves for a human to rule on.
type Decision struct {
	Q         string   `json:"q" yaml:"q"`
	Options   []string `json:"options" yaml:"options"`
	Recommend string   `json:"recommend" yaml:"recommend"`
	Why       string   `json:"why" yaml:"why"`
	// Category is technical, product, security or irreversible. Hooks treat a
	// missing one as needing judgment.
	Category string `json:"category,omitempty" yaml:"category"`
}

// validCategory reports whether a decision may carry category.
func validCategory(category string) bool {
	switch category {
	case "", "technical", "product", "security", "irreversible":
		return true
	}
	return false
}

// ParsePlan reads the YAML frontmatter between the leading "---" lines. Keys
// tix does not own land in Extra for hooks, so other tools can extend plans.
func ParsePlan(data []byte) (Plan, error) {
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	rest, ok := bytes.CutPrefix(data, []byte("---\n"))
	if !ok {
		return Plan{}, errors.New("plan has no frontmatter: expected a leading --- line")
	}
	front, _, ok := bytes.Cut(rest, []byte("\n---"))
	if !ok {
		return Plan{}, errors.New("plan frontmatter is not closed with ---")
	}

	var plan Plan
	if err := yaml.Unmarshal(front, &plan); err != nil {
		return Plan{}, fmt.Errorf("parsing plan frontmatter: %w", err)
	}
	var all map[string]any
	if err := yaml.Unmarshal(front, &all); err != nil {
		return Plan{}, fmt.Errorf("parsing plan frontmatter: %w", err)
	}
	for k, v := range all {
		if !planKeys[k] {
			if plan.Extra == nil {
				plan.Extra = map[string]any{}
			}
			plan.Extra[k] = v
		}
	}
	if plan.Ticket == "" {
		return Plan{}, errors.New("plan frontmatter is missing ticket")
	}
	for _, decision := range plan.Decisions {
		if !validCategory(decision.Category) {
			return Plan{}, fmt.Errorf("decision %q has category %q: use technical, product, security or irreversible", decision.Q, decision.Category)
		}
	}
	return plan, nil
}

// DefaultPlanPath is where a ticket's plan lives in its project's repo.
func DefaultPlanPath(ticket Ticket) (string, error) {
	repo, err := repoPathFor(ticket.Project)
	if err != nil {
		return "", err
	}
	if repo == "" {
		return "", fmt.Errorf("project %q has no repo_path; pass --file", ticket.Project)
	}
	prefix, err := PrefixFor(ticket.Project)
	if err != nil {
		return "", err
	}
	legacy, err := legacyNumber(ticket.ID)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(repo, "plans")
	// A plan written before the ticket's short id grew, or before UUIDs,
	// keeps its old name.
	if existing, err := filepath.Glob(filepath.Join(dir, prefix+"-*.md")); err == nil {
		for _, path := range existing {
			if refMatchesID(strings.TrimSuffix(filepath.Base(path), ".md"), prefix, ticket.ID, legacy) {
				return path, nil
			}
		}
	}
	shorts, err := ShortIDMap()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, FormatID(prefix, ticket.ID, shorts)+".md"), nil
}

func repoPathFor(project string) (string, error) {
	projects, err := ListProjects()
	if err != nil {
		return "", err
	}
	for _, p := range projects {
		if p.Name == project {
			return p.RepoPath, nil
		}
	}
	return "", nil
}

// planHookPath finds the hook that tiers a project's plans: the repo's own
// .tix/plan-hook first, then ~/.tix/plan-hook. "" means no hook, which is tier
// 0, so review is opt-in.
func planHookPath(project string) (string, error) {
	return hookPath(project, "plan-hook")
}

// hookPath finds the named hook in the project's repo .tix directory first,
// then ~/.tix. "" means neither exists.
func hookPath(project, name string) (string, error) {
	var candidates []string
	repo, err := repoPathFor(project)
	if err != nil {
		return "", err
	}
	if repo != "" {
		candidates = append(candidates, filepath.Join(repo, tixDirName, name))
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, tixDirName, name))
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path, nil
		}
	}
	return "", nil
}

// hookCmd runs hook with input as JSON on stdin and TIX_HOOK=name in its
// environment, returning its stdout.
func hookCmd(ctx context.Context, hook, name string, input any) ([]byte, error) {
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("encoding %s hook input: %w", name, err)
	}
	cmd := exec.CommandContext(ctx, hook)
	cmd.Stdin = bytes.NewReader(encoded)
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), "TIX_HOOK="+name)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("running %s hook %s: %w", name, hook, err)
	}
	return out, nil
}

// runPlanHook sends the plan as JSON on stdin and reads back
// {"tier": 0-2, "reason": "...", "triggers": [{"code", "class"}]}. A failing or
// malformed hook is an error rather than tier 0: a broken policy should not
// wave plans through. A review the hook did not explain, with no triggers key or
// none at tier 1+, is recorded as unclassified.
// An epic, when the plan names one, replaces the plan's epic ref in the input.
func runPlanHook(ctx context.Context, hook string, plan Plan, epic *Plan) (Review, error) {
	input, err := hookInput(plan)
	if err != nil {
		return Review{}, err
	}
	if epic != nil {
		if input["epic"], err = hookInput(*epic); err != nil {
			return Review{}, err
		}
	}
	out, err := hookCmd(ctx, hook, "plan", input)
	if err != nil {
		return Review{}, err
	}
	var result struct {
		Tier     *int      `json:"tier"`
		Reason   string    `json:"reason"`
		Triggers []Trigger `json:"triggers"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		return Review{}, fmt.Errorf("parsing plan hook %s output: %w", hook, err)
	}
	if result.Tier == nil || *result.Tier < 0 || *result.Tier > 2 {
		return Review{}, fmt.Errorf("plan hook %s must print a tier from 0 to 2", hook)
	}
	for _, trigger := range result.Triggers {
		if trigger.Code == "" || (trigger.Class != ClassComplexity && trigger.Class != ClassJudgment) {
			return Review{}, fmt.Errorf("plan hook %s printed trigger %q with class %q: each needs a code and a class of complexity or judgment", hook, trigger.Code, trigger.Class)
		}
	}
	// A nil slice means no triggers key; [] at tier 0 means nothing fired.
	if result.Triggers == nil || (*result.Tier > 0 && len(result.Triggers) == 0) {
		result.Triggers = []Trigger{{Code: "unclassified", Class: ClassJudgment}}
	}
	return Review{Tier: *result.Tier, Reason: result.Reason, Triggers: result.Triggers}, nil
}

// nextReview carries an approval across a re-plan only while the content hash
// is unchanged and the tier does not rise; anything else at tier 1+ waits for a
// human.
func nextReview(prev *Review, got Review, hash string) *Review {
	got.Hash = hash
	if got.Tier == 0 {
		return &got
	}
	got.State = ReviewAwaiting
	if prev != nil && prev.State == ReviewApproved && prev.Hash == hash && got.Tier <= prev.Tier {
		got.State = ReviewApproved
		got.ApprovedBy, got.ApprovedAt, got.Actor = prev.ApprovedBy, prev.ApprovedAt, prev.Actor
	}
	return &got
}

type rowQueryer interface {
	sqlQueryer
	QueryRow(query string, args ...any) *sql.Row
}

// approvalHash is what an approval is bound to: the whole plan file and the
// ticket's title, body, parent and dependencies. Priority, order, status and
// notes are left out, so changing them keeps an approval.
func approvalHash(q rowQueryer, id string, plan []byte) (string, error) {
	var title, body, parent string
	if err := q.QueryRow(`SELECT title, COALESCE(body, ''), COALESCE(parent_id, '') FROM tickets WHERE id = ?`, id).Scan(&title, &body, &parent); err != nil {
		return "", fmt.Errorf("loading ticket %s to hash: %w", id, err)
	}
	dependencies, err := queryStrings(q, `SELECT depends_on_id FROM ticket_dependencies WHERE ticket_id = ? ORDER BY depends_on_id`, id)
	if err != nil {
		return "", fmt.Errorf("loading dependencies of %s to hash: %w", id, err)
	}
	// JSON keeps the fields apart, so text cannot move between them unnoticed.
	// The texts are bytes so invalid UTF-8 is not replaced before hashing.
	encoded, err := json.Marshal(struct {
		Plan, Title, Body []byte
		Parent            string
		Dependencies      []string
	}{normalizeText(plan), normalizeText([]byte(title)), normalizeText([]byte(body)), parent, dependencies})
	if err != nil {
		return "", fmt.Errorf("encoding approval content of %s: %w", id, err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// normalizeText drops the differences an editor or checkout makes on its own:
// CRLF line endings and trailing whitespace.
func normalizeText(data []byte) []byte {
	lines := bytes.Split(data, []byte("\n"))
	for i := range lines {
		lines[i] = bytes.TrimRight(lines[i], " \t\r")
	}
	return bytes.TrimRight(bytes.Join(lines, []byte("\n")), "\n")
}

func queryStrings(q sqlQueryer, query string, args ...any) ([]string, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := []string{}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

// revokeApproval returns an approved plan to the review queue because the
// ticket it was approved for has changed. Any other plan is left alone.
func revokeApproval(tx *sql.Tx, id string) error {
	var raw sql.NullString
	if err := tx.QueryRow(`SELECT plan FROM tickets WHERE id = ?`, id).Scan(&raw); err != nil {
		return fmt.Errorf("loading plan to revoke: %w", err)
	}
	if !raw.Valid {
		return nil
	}
	var plan Plan
	if err := json.Unmarshal([]byte(raw.String), &plan); err != nil {
		return fmt.Errorf("decoding cached plan: %w", err)
	}
	if plan.Review == nil || plan.Review.State != ReviewApproved {
		return nil
	}
	plan.Review.State = ReviewAwaiting
	plan.Review.ApprovedBy, plan.Review.ApprovedAt, plan.Review.Actor = "", "", ""
	if err := storePlan(tx, id, plan); err != nil {
		return err
	}
	// A plan event restarts the wait that the queue and stats measure.
	return recordEvent(tx, id, "plan", plan.Review)
}

// verifyPlan rehashes the plan file on disk and the ticket against what was
// indexed, and returns the plan as it now stands, or nil for a ticket without
// one. A changed tier 0 plan is indexed again so the plan hook can re-tier it;
// any other changed plan loses its approval.
func verifyPlan(ctx context.Context, id string) (*Plan, error) {
	plan, err := planFor(id)
	if err != nil || plan == nil {
		return nil, err
	}
	data, err := os.ReadFile(plan.Path)
	if err != nil {
		return nil, fmt.Errorf("reading plan (run tix plan --file if it moved): %w", err)
	}
	hash, err := approvalHash(db, id, data)
	if err != nil {
		return nil, err
	}
	if plan.Review != nil && plan.Review.Hash == hash {
		return plan, nil
	}
	if plan.Review != nil && plan.Review.Tier > 0 {
		tx, err := db.Begin()
		if err != nil {
			return nil, fmt.Errorf("beginning revoke transaction: %w", err)
		}
		defer tx.Rollback()
		if err := revokeApproval(tx, id); err != nil {
			return nil, fmt.Errorf("revoking approval of %s: %w", id, err)
		}
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("committing revoked approval: %w", err)
		}
		return nil, fmt.Errorf("%w: %s or its ticket changed since it was indexed; run tix plan --file on it and get it approved", ErrAwaitingReview, plan.Path)
	}
	if plan.Review != nil && plan.Review.Hooked {
		ticket, err := Show(id)
		if err != nil {
			return nil, err
		}
		hook, err := planHookPath(ticket.Project)
		if err != nil {
			return nil, err
		}
		if hook == "" {
			return nil, fmt.Errorf("plan %s changed and the plan hook that tiered it is missing; restore the hook", plan.Path)
		}
	}
	indexed, err := IndexPlan(ctx, id, plan.Path)
	if err != nil {
		return nil, fmt.Errorf("re-evaluating changed plan: %w", err)
	}
	if indexed.Review.State == ReviewAwaiting {
		return nil, fmt.Errorf("%w: changed plan %s is now tier %d", ErrAwaitingReview, plan.Path, indexed.Review.Tier)
	}
	return &indexed, nil
}

// IndexPlan parses the plan at path (or the default path when empty), runs the
// project's plan hook on it, and replaces the ticket's cached plan. The
// returned plan's Review is awaiting_review when a human must rule first.
func IndexPlan(ctx context.Context, id string, path string) (Plan, error) {
	ticket, err := Show(id)
	if err != nil {
		return Plan{}, err
	}
	if path == "" {
		if path, err = DefaultPlanPath(ticket); err != nil {
			return Plan{}, err
		}
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return Plan{}, fmt.Errorf("reading plan: %w", err)
	}
	plan, err := ParsePlan(data)
	if err != nil {
		return Plan{}, fmt.Errorf("%s: %w", path, err)
	}
	prefix, err := PrefixFor(ticket.Project)
	if err != nil {
		return Plan{}, err
	}
	shorts, err := ShortIDMap()
	if err != nil {
		return Plan{}, err
	}
	// The ticket field is matched as a ref behind the project key, not as a
	// string: a plan written as ti-47 before UUIDs, or before its short id
	// grew, still names the ticket.
	if got, err := ResolveRef(plan.Ticket); err != nil || got != id || !strings.HasPrefix(plan.Ticket, prefix+"-") {
		return Plan{}, fmt.Errorf("%s: plan is for ticket %q, not %q", path, plan.Ticket, FormatID(prefix, id, shorts))
	}
	plan.Path = path
	if err := validateConcepts(ticket.Project, plan); err != nil {
		return Plan{}, fmt.Errorf("%s: %w", path, err)
	}
	var epic *Plan
	epicID := ""
	if plan.Epic != "" {
		if epicID, epic, err = approvedEpic(id, plan.Epic); err != nil {
			return Plan{}, fmt.Errorf("%s: %w", path, err)
		}
		plan.Epic = epic.Ticket
	}

	hook, err := planHookPath(ticket.Project)
	if err != nil {
		return Plan{}, err
	}
	got := Review{}
	if hook != "" {
		if got, err = runPlanHook(ctx, hook, plan, epic); err != nil {
			return Plan{}, err
		}
		got.Hooked = true
	}
	if got.Tier == 0 && epic != nil {
		got.InheritedFrom = plan.Epic
	}
	var prev *Review
	if ticket.Plan != nil {
		prev = ticket.Plan.Review
	}
	if got.Tier > 0 && len(plan.Acceptance) == 0 {
		return Plan{}, fmt.Errorf("%s: tier %d plans need acceptance criteria: list observable, testable statements under acceptance", path, got.Tier)
	}

	// The lease check and the store share a transaction, so two agents
	// planning the same concept cannot both pass the check.
	tx, err := db.Begin()
	if err != nil {
		return Plan{}, fmt.Errorf("beginning plan transaction: %w", err)
	}
	defer tx.Rollback()
	if err := checkLeases(tx, ticket, prefix, shorts, epicID, plan); err != nil {
		return Plan{}, err
	}
	hash, err := approvalHash(tx, id, data)
	if err != nil {
		return Plan{}, err
	}
	plan.Review = nextReview(prev, got, hash)
	if err := storePlan(tx, id, plan); err != nil {
		return Plan{}, err
	}
	if err := recordEvent(tx, id, "plan", plan.Review); err != nil {
		return Plan{}, err
	}
	if err := tx.Commit(); err != nil {
		return Plan{}, fmt.Errorf("committing plan: %w", err)
	}
	return plan, nil
}

// approvedEpic loads the plan a child names as its epic. Only an approved plan
// counts: its approval is the review the child inherits.
func approvedEpic(childID string, ref string) (string, *Plan, error) {
	epicID, err := ResolveRef(ref)
	if err != nil {
		return "", nil, fmt.Errorf("epic %s: %w", ref, err)
	}
	if epicID == childID {
		return "", nil, errors.New("a plan cannot name its own ticket as its epic")
	}
	epic, err := Show(epicID)
	if err != nil {
		return "", nil, fmt.Errorf("epic %s: %w", ref, err)
	}
	if epic.Plan == nil || epic.Plan.Review == nil || epic.Plan.Review.State != ReviewApproved {
		return "", nil, fmt.Errorf("epic %s has no approved plan; plan and approve it first", ref)
	}
	// Epics are one level deep. The lease check exempts only the epic a plan
	// names, so an epic that is itself part of another epic would conflict
	// with its own parent's leases.
	if epic.ParentID != nil {
		return "", nil, fmt.Errorf("epic %s is a child of %s, and epics are one level deep: name %s as the epic and add new tickets under it as siblings", ref, *epic.ParentID, *epic.ParentID)
	}
	if epic.Plan.Epic != "" {
		return "", nil, fmt.Errorf("epic %s names %s as its own epic, and epics are one level deep: name %s as the epic instead", ref, epic.Plan.Epic, epic.Plan.Epic)
	}
	return epicID, epic.Plan, nil
}

// Lease is a concept an in_progress ticket's plan claims within its project.
type Lease struct {
	Project  string `json:"project"`
	Concept  string `json:"concept"`
	TicketID string `json:"ticket_id"`
}

// Leases are derived from cached plans rather than stored: a ticket holds its
// plan's concepts and new_concepts exactly while it is in_progress, so done,
// rm, and a return to open release them with nothing to clean up, and a
// crashed agent's leases surface through its stale ticket.
const leasesQuery = `
	SELECT t.project, c.value, t.id FROM tickets t, json_each(t.plan, '$.concepts') c
	 WHERE t.status = 'in_progress' AND t.plan IS NOT NULL AND c.value IS NOT NULL AND t.project = ?
	UNION
	SELECT t.project, c.value, t.id FROM tickets t, json_each(t.plan, '$.new_concepts') c
	 WHERE t.status = 'in_progress' AND t.plan IS NOT NULL AND c.value IS NOT NULL AND t.project = ?
	ORDER BY 2, 3`

// Leases lists the project's active concept leases, by concept.
func Leases(project string) ([]Lease, error) {
	project, err := ResolveProject(project)
	if err != nil {
		return nil, err
	}
	return queryLeases(db, project)
}

func queryLeases(q sqlQueryer, project string) ([]Lease, error) {
	rows, err := q.Query(leasesQuery, project, project)
	if err != nil {
		return nil, fmt.Errorf("listing leases: %w", err)
	}
	defer rows.Close()
	var leases []Lease
	for rows.Next() {
		var lease Lease
		if err := rows.Scan(&lease.Project, &lease.Concept, &lease.TicketID); err != nil {
			return nil, fmt.Errorf("scanning lease: %w", err)
		}
		leases = append(leases, lease)
	}
	return leases, rows.Err()
}

// checkLeases fails when another in_progress ticket in the project already
// leases a concept the plan declares. The plan's own epic is exempt: its
// leases cover the work the child is carrying out.
// prefix, shorts, and epicID (the plan's resolved epic, or "") are resolved
// by the caller: the transaction q belongs to holds the only connection.
func checkLeases(q sqlQueryer, ticket Ticket, prefix string, shorts map[string]string, epicID string, plan Plan) error {
	wanted := map[string]bool{}
	for _, concepts := range [][]string{plan.Concepts, plan.NewConcepts} {
		for _, concept := range concepts {
			wanted[concept] = true
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	leases, err := queryLeases(q, ticket.Project)
	if err != nil {
		return err
	}
	for _, lease := range leases {
		if lease.TicketID != ticket.ID && wanted[lease.Concept] && lease.TicketID != epicID {
			return fmt.Errorf("concept %q is leased by %s in project %q; wait for it or coordinate",
				lease.Concept, FormatID(prefix, lease.TicketID, shorts), lease.Project)
		}
	}
	return nil
}

// Concept is an entry in the repo's concepts.yaml registry. LeasedBy lists the
// in_progress tickets whose plans hold it.
type Concept struct {
	Name     string   `json:"name" yaml:"name"`
	Owner    string   `json:"owner,omitempty" yaml:"owner"`
	Module   string   `json:"module,omitempty" yaml:"module"`
	LeasedBy []string `json:"leased_by,omitempty" yaml:"-"`
}

// ErrNoRegistry means the project's repo has no concepts.yaml, so concepts go
// unvalidated: repos adopt the registry when they are ready.
var ErrNoRegistry = errors.New("no " + conceptsFile + " registry")

// readRegistry loads concepts.yaml from the project's repo_path.
func readRegistry(project string) ([]Concept, error) {
	repo, err := repoPathFor(project)
	if err != nil {
		return nil, err
	}
	if repo == "" {
		return nil, fmt.Errorf("project %q has no repo_path: %w", project, ErrNoRegistry)
	}
	path := filepath.Join(repo, conceptsFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", repo, ErrNoRegistry)
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	concepts, err := parseConcepts(data)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	return concepts, nil
}

// validateConcepts rejects plan concepts the registry does not define, which
// catches a plan naming an existing thing differently. Names in new_concepts
// are exempt: the plan is adding them.
func validateConcepts(project string, plan Plan) error {
	registry, err := readRegistry(project)
	if errors.Is(err, ErrNoRegistry) {
		fmt.Fprintf(os.Stderr, "warning: %v; skipping concept validation\n", err)
		return nil
	}
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, c := range registry {
		known[c.Name] = true
	}
	for _, c := range plan.NewConcepts {
		known[c] = true
	}
	var unknown []string
	for _, c := range plan.Concepts {
		if !known[c] {
			unknown = append(unknown, c)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("concepts not in %s: %s; use a registered name (tix concepts) or list it in new_concepts",
			conceptsFile, strings.Join(unknown, ", "))
	}
	return nil
}

// InitRegistry creates an empty concepts.yaml in dir, refusing to overwrite
// one that exists, and returns its path.
func InitRegistry(dir string) (string, error) {
	path := filepath.Join(dir, conceptsFile)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("%s already exists", path)
	}
	if err != nil {
		return "", fmt.Errorf("creating %s: %w", path, err)
	}
	_, err = f.WriteString(registryTemplate)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", fmt.Errorf("writing %s: %w", path, err)
	}
	return path, nil
}

const registryTemplate = `# Concepts this repo defines. tix plan rejects plan concepts missing here
# unless the plan lists them in new_concepts. Entries look like:
#
# auth:
#   owner: team-a
#   module: internal/auth
`

// Concepts lists the project's registry with each concept's active leases.
func Concepts(project string) ([]Concept, error) {
	project, err := ResolveProject(project)
	if err != nil {
		return nil, err
	}
	concepts, err := readRegistry(project)
	if err != nil {
		return nil, err
	}
	leases, err := queryLeases(db, project)
	if err != nil {
		return nil, err
	}
	for i := range concepts {
		for _, lease := range leases {
			if lease.Concept == concepts[i].Name {
				concepts[i].LeasedBy = append(concepts[i].LeasedBy, lease.TicketID)
			}
		}
	}
	return concepts, nil
}

// Approve records a human's sign-off on a plan awaiting review. The project's
// approve hook, if any, runs first with {ticket, plan} on stdin; a non-zero
// exit leaves the plan awaiting review. It refuses a plan file or ticket that
// changed since tix plan indexed it, since the tier and the reviewer saw the
// indexed content. actor is the caller's own account of itself.
func Approve(ctx context.Context, id string, actor string) (Plan, error) {
	plan, err := planFor(id)
	if err != nil {
		return Plan{}, err
	}
	if plan == nil || plan.Review == nil || plan.Review.State != ReviewAwaiting {
		return Plan{}, fmt.Errorf("ticket %s has no plan awaiting review", id)
	}
	ticket, err := Show(id)
	if err != nil {
		return Plan{}, err
	}
	hook, err := hookPath(ticket.Project, "approve-hook")
	if err != nil {
		return Plan{}, err
	}
	data, err := os.ReadFile(plan.Path)
	if err != nil {
		return Plan{}, fmt.Errorf("reading plan (run tix plan --file if it moved): %w", err)
	}
	if hook != "" {
		// Extensions are not cached, so read them back from the plan file.
		parsed, err := ParsePlan(data)
		if err != nil {
			return Plan{}, fmt.Errorf("%s: %w", plan.Path, err)
		}
		plan.Extra = parsed.Extra
		input, err := hookInput(*plan)
		if err != nil {
			return Plan{}, err
		}
		if _, err := hookCmd(ctx, hook, "approve", map[string]any{"ticket": ticket, "plan": input}); err != nil {
			return Plan{}, err
		}
	}
	osUser, err := user.Current()
	if err != nil {
		return Plan{}, fmt.Errorf("looking up the approving user: %w", err)
	}
	tx, err := db.Begin()
	if err != nil {
		return Plan{}, fmt.Errorf("beginning approve transaction: %w", err)
	}
	defer tx.Rollback()
	// Hashed after the hook, so a ticket edited while it ran is caught.
	hash, err := approvalHash(tx, id, data)
	if err != nil {
		return Plan{}, err
	}
	if plan.Review.Hash != "" && plan.Review.Hash != hash {
		return Plan{}, fmt.Errorf("ticket %s or its plan changed since it was indexed; run tix plan again before approving", id)
	}
	plan.Review.State = ReviewApproved
	plan.Review.Hash = hash
	plan.Review.ApprovedBy = osUser.Username
	plan.Review.ApprovedAt = time.Now().UTC().Format(time.RFC3339)
	plan.Review.Actor = actor
	if err := storePlan(tx, id, *plan); err != nil {
		return Plan{}, err
	}
	if err := recordEvent(tx, id, "approve", map[string]any{
		"tier":        plan.Review.Tier,
		"hash":        hash,
		"approved_by": plan.Review.ApprovedBy,
		"actor":       actor,
	}); err != nil {
		return Plan{}, err
	}
	if err := tx.Commit(); err != nil {
		return Plan{}, fmt.Errorf("committing approval: %w", err)
	}
	return *plan, nil
}

func storePlan(exec sqlExecer, id string, plan Plan) error {
	encoded, err := json.Marshal(plan)
	if err != nil {
		return fmt.Errorf("encoding plan: %w", err)
	}
	if _, err := exec.Exec(`UPDATE tickets SET plan = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, string(encoded), id); err != nil {
		return fmt.Errorf("storing plan: %w", err)
	}
	return nil
}

// planFor returns a ticket's cached plan, or nil when none has been indexed.
func planFor(id string) (*Plan, error) {
	var raw sql.NullString
	if err := db.QueryRow(`SELECT plan FROM tickets WHERE id = ?`, id).Scan(&raw); err != nil {
		return nil, fmt.Errorf("loading plan: %w", err)
	}
	if !raw.Valid {
		return nil, nil
	}
	var plan Plan
	if err := json.Unmarshal([]byte(raw.String), &plan); err != nil {
		return nil, fmt.Errorf("decoding cached plan: %w", err)
	}
	return &plan, nil
}
