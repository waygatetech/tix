package tix

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const overrideSecret = "correct horse battery staple"

// fakeHash stands in for the root-owned hash file, which a test cannot create.
type fakeHash struct {
	sum []byte
	err error
}

func (f fakeHash) Hash() ([]byte, error) { return f.sum, f.err }

func hashOf(secret string) fakeHash {
	sum := sha256.Sum256([]byte(secret))
	return fakeHash{sum: sum[:]}
}

// overrideTicket is an open ticket in a fresh database.
func overrideTicket(t *testing.T) string {
	t.Helper()
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	newProjects(t, "app")
	return addOverrideTicket(t, "app")
}

func addOverrideTicket(t *testing.T, project string, dependsOn ...string) string {
	t.Helper()
	id, err := Add("change", "", 1, project, nil, dependsOn...)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	return id
}

// ticketState is everything a refused override must leave alone.
func ticketState(t *testing.T, id string) (Ticket, []Event) {
	t.Helper()
	ticket, err := Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	events, err := Events(id)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	return ticket, events
}

func requireUnchanged(t *testing.T, id string, ticket Ticket, events []Event) {
	t.Helper()
	gotTicket, gotEvents := ticketState(t, id)
	if !reflect.DeepEqual(gotTicket, ticket) {
		t.Errorf("ticket = %+v, want it unchanged from %+v", gotTicket, ticket)
	}
	if !reflect.DeepEqual(gotEvents, events) {
		t.Errorf("events = %+v, want them unchanged from %+v", gotEvents, events)
	}
}

func TestOverrideRefusals(t *testing.T) {
	good := hashOf(overrideSecret)
	hashErr := errors.New("hash unavailable")
	tests := []struct {
		name    string
		reason  string
		secret  string
		hash    SecretHash
		wantErr error // checked with errors.Is when set
	}{
		{"wrong secret", "urgent", "guess", good, nil},
		{"empty secret", "urgent", "", good, nil},
		{"empty secret matching an empty-string hash", "urgent", "", hashOf(""), nil},
		{"secret with trailing newline", "urgent", overrideSecret + "\n", good, nil},
		{"secret with surrounding space", "urgent", " " + overrideSecret, good, nil},
		{"secret in another case", "urgent", strings.ToUpper(overrideSecret), good, nil},
		{"hex hash given as the secret", "urgent", hex.EncodeToString(good.sum), good, nil},
		{"empty reason", "", overrideSecret, good, nil},
		{"blank reason", " \t\n", overrideSecret, good, nil},
		{"hash unavailable", "urgent", overrideSecret, fakeHash{err: hashErr}, hashErr},
		{"hash error beside a matching sum", "urgent", overrideSecret, fakeHash{sum: good.sum, err: hashErr}, hashErr},
		{"no hash bytes", "urgent", overrideSecret, fakeHash{}, nil},
		{"truncated hash", "urgent", overrideSecret, fakeHash{sum: good.sum[:16]}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := overrideTicket(t)
			dependent := addOverrideTicket(t, "app", id)
			ticket, events := ticketState(t, id)

			err := Override(context.Background(), id, tt.reason, tt.secret, tt.hash)
			if err == nil {
				t.Fatal("Override succeeded, want an error")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want it to wrap %v", err, tt.wantErr)
			}
			if tt.secret != "" && strings.Contains(err.Error(), strings.TrimSpace(tt.secret)) {
				t.Errorf("err = %v, want it not to echo the secret", err)
			}
			requireUnchanged(t, id, ticket, events)
			requireStatus(t, dependent, "blocked")
		})
	}
}

func TestOverrideUnknownTicket(t *testing.T) {
	overrideTicket(t)
	const missing = "00000000-0000-4000-8000-000000000000"
	if err := Override(context.Background(), missing, "urgent", overrideSecret, hashOf(overrideSecret)); err == nil {
		t.Fatal("Override of a missing ticket succeeded")
	}
	events, err := Events(missing)
	if err != nil || len(events) != 0 {
		t.Fatalf("events = %v, %v, want none", events, err)
	}
}

func TestOverrideCloses(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T) string
	}{
		{"open ticket", overrideTicket},
		{"claimed ticket", func(t *testing.T) string {
			id := overrideTicket(t)
			if _, err := Claim(id); err != nil {
				t.Fatalf("Claim: %v", err)
			}
			return id
		}},
		{"unplanned changes with gates required and no hooks", func(t *testing.T) string {
			id, _, repo, _ := changeRepo(t)
			writeFile(t, filepath.Join(repo, "dirty.go"), "new\n")
			if _, err := SetGatesRequired("app", true); err != nil {
				t.Fatalf("SetGatesRequired: %v", err)
			}
			return id
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := tt.setup(t)
			_, before := ticketState(t, id)
			current, err := user.Current()
			if err != nil {
				t.Fatalf("user.Current: %v", err)
			}
			// The recorded user is the OS account, not what the environment says.
			t.Setenv("USER", "someone-else")

			const reason = "gate is broken"
			if err := Override(context.Background(), id, reason, overrideSecret, hashOf(overrideSecret)); err != nil {
				t.Fatalf("Override: %v", err)
			}

			requireStatus(t, id, "done")
			_, events := ticketState(t, id)
			added := events[len(before):]
			kinds := []string{}
			for _, e := range added {
				kinds = append(kinds, e.Event)
			}
			if !slices.Equal(kinds, []string{"override", "done"}) {
				t.Fatalf("new events = %v, want [override done]", kinds)
			}
			var data map[string]string
			if err := json.Unmarshal(added[0].Data, &data); err != nil {
				t.Fatalf("decoding override data %q: %v", added[0].Data, err)
			}
			if want := map[string]string{"reason": reason, "user": current.Username}; !reflect.DeepEqual(data, want) {
				t.Errorf("override data = %v, want %v", data, want)
			}
			for _, e := range events {
				if strings.Contains(string(e.Data), overrideSecret) {
					t.Errorf("%s event records the secret: %s", e.Event, e.Data)
				}
			}

			rows, err := ListEvents(EventsQuery{Kinds: []string{"override"}})
			if err != nil {
				t.Fatalf("ListEvents: %v", err)
			}
			if len(rows) != 1 || rows[0].Ticket != id || rows[0].Reason != reason {
				t.Errorf("override events = %+v, want one for %s with reason %q", rows, id, reason)
			}
		})
	}
}

func TestOverrideDoneTicket(t *testing.T) {
	tests := []struct {
		name  string
		close func(id string) error
	}{
		{"closed by done", Done},
		{"closed by override", func(id string) error {
			return Override(context.Background(), id, "first", overrideSecret, hashOf(overrideSecret))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := overrideTicket(t)
			if err := tt.close(id); err != nil {
				t.Fatalf("closing: %v", err)
			}
			ticket, events := ticketState(t, id)

			if err := Override(context.Background(), id, "again", overrideSecret, hashOf(overrideSecret)); err == nil {
				t.Fatal("Override of a done ticket succeeded")
			}
			requireUnchanged(t, id, ticket, events)
		})
	}
}

func TestOverrideUnblocksDependents(t *testing.T) {
	id := overrideTicket(t)
	other := addOverrideTicket(t, "app")
	only := addOverrideTicket(t, "app", id)
	both := addOverrideTicket(t, "app", id, other)
	requireStatus(t, only, "blocked")
	requireStatus(t, both, "blocked")

	if err := Override(context.Background(), id, "urgent", overrideSecret, hashOf(overrideSecret)); err != nil {
		t.Fatalf("Override: %v", err)
	}
	requireStatus(t, only, "open")
	requireStatus(t, both, "blocked")
}

func TestStatsCountsOverrides(t *testing.T) {
	overrideTicket(t)
	newProjects(t, "zen")
	override := func(project, secret string) error {
		return Override(context.Background(), addOverrideTicket(t, project), "urgent", secret, hashOf(overrideSecret))
	}
	for _, project := range []string{"app", "app", "zen"} {
		if err := override(project, overrideSecret); err != nil {
			t.Fatalf("Override: %v", err)
		}
	}
	if err := override("app", "wrong"); err == nil {
		t.Fatal("Override with a wrong secret succeeded")
	}
	if err := Done(addOverrideTicket(t, "app")); err != nil {
		t.Fatalf("Done: %v", err)
	}

	tests := []struct {
		name  string
		query StatsQuery
		want  int
	}{
		{"all projects", StatsQuery{}, 3},
		{"one project", StatsQuery{Project: "app"}, 2},
		{"other project", StatsQuery{Project: "zen"}, 1},
		{"window after the overrides", StatsQuery{Since: time.Now().UTC().Add(time.Hour)}, 0},
		{"grouped by tier", StatsQuery{By: StatsByTier}, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stats, err := BuildStats(tt.query)
			if err != nil {
				t.Fatalf("BuildStats: %v", err)
			}
			if stats.Total.Overrides != tt.want {
				t.Errorf("total overrides = %d, want %d", stats.Total.Overrides, tt.want)
			}
			if tt.query.By != "" {
				sum := 0
				for _, g := range stats.Groups {
					sum += g.Overrides
				}
				if sum != tt.want {
					t.Errorf("group overrides sum = %d, want %d", sum, tt.want)
				}
			}
			encoded, err := json.Marshal(stats.Total)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			// A zero count may be omitted or written as 0.
			got, _ := decoded["overrides"].(float64)
			if int(got) != tt.want {
				t.Errorf(`JSON "overrides" = %v, want %d`, decoded["overrides"], tt.want)
			}
		})
	}
}

// rootFile is an existing root-owned file the caller cannot write. It passes
// the hash file checks and then fails to parse.
const rootFile = "/etc/hosts"

func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root owns and can write everything")
	}
}

// hashFile writes a well-formed hash file for overrideSecret, owned by the
// caller, so that only the ownership and permission checks can refuse it.
func hashFile(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, "override.sha256")
	content := hex.EncodeToString(hashOf(overrideSecret).sum) + "  -\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	return path
}

// readOnlyDir drops write permission on dir until the test ends.
func readOnlyDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Errorf("Chmod: %v", err)
		}
	})
}

func TestRootHashFileRefused(t *testing.T) {
	skipAsRoot(t)
	tests := []struct {
		name string
		path func(t *testing.T) string
	}{
		{"empty path", func(*testing.T) string { return "" }},
		{"missing file", func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent") }},
		{"missing directory", func(t *testing.T) string { return filepath.Join(t.TempDir(), "no", "absent") }},
		{"caller-owned writable file", func(t *testing.T) string { return hashFile(t, t.TempDir(), 0o600) }},
		{"caller-owned read-only file", func(t *testing.T) string { return hashFile(t, t.TempDir(), 0o400) }},
		{"caller-owned read-only file and directory", func(t *testing.T) string {
			dir := t.TempDir()
			path := hashFile(t, dir, 0o400)
			readOnlyDir(t, dir)
			return path
		}},
		{"symlink to a caller-owned file", func(t *testing.T) string {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(hashFile(t, t.TempDir(), 0o400), link); err != nil {
				t.Fatalf("Symlink: %v", err)
			}
			return link
		}},
		{"caller-owned directory", func(t *testing.T) string { return t.TempDir() }},
		{"root-owned directory", func(*testing.T) string { return "/etc" }},
		{"root-owned device", func(*testing.T) string { return os.DevNull }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := tt.path(t)
			sum, err := RootHashFile(path).Hash()
			if err == nil {
				t.Fatalf("Hash(%q) = %x, want it refused", path, sum)
			}

			id := overrideTicket(t)
			ticket, events := ticketState(t, id)
			if err := Override(context.Background(), id, "urgent", overrideSecret, RootHashFile(path)); err == nil {
				t.Fatalf("Override with hash file %q succeeded", path)
			}
			requireUnchanged(t, id, ticket, events)
		})
	}
}

// hashError is the error for path with the path itself masked, so that errors
// for two files can be compared by their cause.
func hashError(t *testing.T, path string) string {
	t.Helper()
	sum, err := RootHashFile(path).Hash()
	if err == nil {
		t.Fatalf("Hash(%q) = %x, want an error", path, sum)
	}
	message := err.Error()
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		message = strings.ReplaceAll(message, resolved, "FILE")
	}
	return strings.ReplaceAll(message, path, "FILE")
}

// A root-owned file the caller cannot write gets as far as being parsed.
func TestRootHashFileAcceptsRootOwnedFile(t *testing.T) {
	skipAsRoot(t)
	if _, err := os.Stat(rootFile); err != nil {
		t.Skipf("no %s: %v", rootFile, err)
	}
	got := hashError(t, rootFile)
	_, err := RootHashFile(rootFile).Hash()
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		t.Errorf("Hash(%s) err = %v, want a parse error", rootFile, err)
	}
	if refused := hashError(t, hashFile(t, t.TempDir(), 0o400)); got == refused {
		t.Errorf("Hash(%s) err = %q, the same as for a caller-owned file, want a parse error", rootFile, got)
	}
}

// A hard link gives a root-owned file a parent the caller controls, which is
// the one way to test the parent checks without being root.
func TestRootHashFileRefusesWritableParents(t *testing.T) {
	skipAsRoot(t)
	source, err := filepath.EvalSymlinks(rootFile)
	if err != nil {
		t.Skipf("no %s: %v", rootFile, err)
	}
	tests := []struct {
		name     string
		readOnly bool // the file's directory, leaving only its parent writable
	}{
		{"writable directory", false},
		{"writable grandparent", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "tix")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatalf("Mkdir: %v", err)
			}
			link := filepath.Join(dir, "override.sha256")
			if err := os.Link(source, link); err != nil {
				t.Skipf("cannot hard link a root-owned file here: %v", err)
			}
			if tt.readOnly {
				readOnlyDir(t, dir)
			}
			// The same file parses in /etc, so a different error is a refusal.
			if got := hashError(t, link); got == hashError(t, rootFile) {
				t.Errorf("Hash err = %q, the same parse error as for %s, want the parent refused", got, rootFile)
			}
		})
	}
}
