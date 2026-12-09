package tix

import (
	"maps"
	"math"
	"slices"
	"testing"
	"time"
)

func TestBuildStats(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme", "zen")

	add := func(project string) string {
		id, err := Add("t", "", 1, project, nil)
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		return id
	}
	now := time.Now().UTC()
	event := func(id string, name string, ago time.Duration, data string) {
		var d any
		if data != "" {
			d = data
		}
		if _, err := db.Exec(`INSERT INTO ticket_events (ticket_id, event, at, data) VALUES (?, ?, ?, ?)`,
			id, name, now.Add(-ago).Format("2006-01-02 15:04:05"), d); err != nil {
			t.Fatalf("insert %s: %v", name, err)
		}
	}

	a, b, waiting, old, other := add("acme"), add("acme"), add("acme"), add("acme"), add("zen")
	event(a, "claim", 50*time.Hour, "")
	event(a, "plan", 49*time.Hour, `{"tier":1,"state":"awaiting_review"}`)
	event(a, "approve", 45*time.Hour, `{"tier":1}`)
	event(a, "done_attempt", 42*time.Hour, `{"result":"fail","stage":"test","output":{"findings":[{"reviewer":"r1","blocking":true},{"reviewer":"r1","blocking":false}]}}`)
	event(a, "done_attempt", 41*time.Hour, `{"result":"pass"}`)
	event(a, "done", 40*time.Hour, "")
	event(a, "reject", 39*time.Hour, "")
	event(b, "claim", 30*time.Hour, "")
	event(b, "plan", 29*time.Hour, `{"tier":0}`)
	event(b, "done_attempt", 11*time.Hour, `{"result":"pass","output":"not json"}`)
	event(b, "done", 10*time.Hour, "")
	event(b, "reopen", 5*time.Hour, "")
	event(waiting, "plan", time.Hour, `{"tier":2,"state":"awaiting_review"}`)
	event(old, "claim", 60*24*time.Hour, "")
	event(old, "done", 59*24*time.Hour, "")
	event(other, "claim", 2*time.Hour, "")
	event(other, "done", time.Hour, "")

	since := now.Add(-30 * 24 * time.Hour)
	stats, err := BuildStats(StatsQuery{Project: "acme", Since: since})
	if err != nil {
		t.Fatalf("BuildStats: %v", err)
	}
	total := stats.Total
	intEqual := func(t *testing.T, name string, got, want int) {
		t.Helper()
		if got != want {
			t.Errorf("%s = %d, want %d", name, got, want)
		}
	}
	tests := []struct {
		name  string
		check func(t *testing.T)
	}{
		{"window and project filter tickets", func(t *testing.T) { intEqual(t, "tickets", total.Tickets, 3) }},
		{"done counts in-window closes", func(t *testing.T) { intEqual(t, "done", total.Done, 2) }},
		{"cycle time percentiles", func(t *testing.T) {
			if total.CycleP50Hours == nil || *total.CycleP50Hours != 10 || *total.CycleP90Hours != 20 {
				t.Errorf("cycle p50/p90 = %v/%v, want 10/20", total.CycleP50Hours, total.CycleP90Hours)
			}
		}},
		{"failures by stage", func(t *testing.T) {
			intEqual(t, "failures", total.DoneFailures, 1)
			intEqual(t, "test stage", total.FailuresByStage["test"], 1)
		}},
		{"blocking findings by reviewer", func(t *testing.T) {
			if total.BlockingFindings == nil || *total.BlockingFindings != 1 {
				t.Fatalf("blocking = %v, want 1", total.BlockingFindings)
			}
			intEqual(t, "r1", total.BlockingByReviewer["r1"], 1)
		}},
		{"rejects and reopens", func(t *testing.T) {
			intEqual(t, "rejects", total.Rejects, 1)
			intEqual(t, "reopens", total.Reopens, 1)
			if total.RejectRate != 0.5 {
				t.Errorf("reject rate = %v, want 0.5", total.RejectRate)
			}
		}},
		{"awaiting review time", func(t *testing.T) {
			if total.AwaitingReviewHours != 4 {
				t.Errorf("awaiting = %v, want 4", total.AwaitingReviewHours)
			}
		}},
		{"tier distribution", func(t *testing.T) {
			if want := map[string]int{"0": 1, "1": 1, "2": 1}; !maps.Equal(total.Tiers, want) {
				t.Errorf("tiers = %v, want %v", total.Tiers, want)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.check)
	}

	t.Run("by tier keeps findings absent where none were reported", func(t *testing.T) {
		stats, err := BuildStats(StatsQuery{Project: "acme", Since: since, By: StatsByTier})
		if err != nil {
			t.Fatalf("BuildStats: %v", err)
		}
		keys := []string{}
		for _, g := range stats.Groups {
			keys = append(keys, g.Key)
		}
		if !slices.Equal(keys, []string{"0", "1", "2"}) {
			t.Fatalf("keys = %v", keys)
		}
		if stats.Groups[0].BlockingFindings != nil {
			t.Errorf("tier 0 blocking = %v, want absent", *stats.Groups[0].BlockingFindings)
		}
	})

	t.Run("by week fills weeks and tracks the review queue", func(t *testing.T) {
		stats, err := BuildStats(StatsQuery{Project: "acme", Since: since, By: StatsByWeek})
		if err != nil {
			t.Fatalf("BuildStats: %v", err)
		}
		if len(stats.Groups) < 5 {
			t.Fatalf("got %d weeks, want every week since the window opened", len(stats.Groups))
		}
		last := stats.Groups[len(stats.Groups)-1]
		if last.QueueDepth == nil || *last.QueueDepth != 1 {
			t.Errorf("current queue depth = %v, want 1", last.QueueDepth)
		}
	})

	t.Run("rejects an unknown grouping", func(t *testing.T) {
		if _, err := BuildStats(StatsQuery{By: "month"}); err == nil {
			t.Error("BuildStats(by month) succeeded")
		}
	})
}

func TestBuildStatsInherited(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")
	ids := map[string]string{}
	for _, name := range []string{"inherited", "reviewed"} {
		id, err := Add(name, "", 1, "acme", nil)
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		ids[name] = id
	}
	for _, e := range []struct {
		ticket, event, data string
	}{
		{"inherited", "plan", `{"tier":0,"inherited_from":"ac-9"}`},
		{"inherited", "done", ""},
		{"inherited", "reopen", ""},
		{"reviewed", "plan", `{"tier":0}`},
		{"reviewed", "done", ""},
	} {
		var data any
		if e.data != "" {
			data = e.data
		}
		if _, err := db.Exec(`INSERT INTO ticket_events (ticket_id, event, data) VALUES (?, ?, ?)`, ids[e.ticket], e.event, data); err != nil {
			t.Fatalf("insert %s: %v", e.event, err)
		}
	}

	stats, err := BuildStats(StatsQuery{Project: "acme", By: StatsByTier})
	if err != nil {
		t.Fatalf("BuildStats: %v", err)
	}
	reopens := map[string]float64{}
	for _, g := range stats.Groups {
		reopens[g.Key] = g.ReopenRate
	}
	if want := map[string]float64{"0": 0, "inherited": 1}; !maps.Equal(reopens, want) {
		t.Fatalf("reopen rate by tier = %v, want %v", reopens, want)
	}
}

func TestBuildStatsSplits(t *testing.T) {
	old := time.Now().UTC().Add(-48 * time.Hour).Format("2006-01-02 15:04:05")
	tests := []struct {
		name       string
		project    string
		plain      int // tickets filed in acme without a split origin
		splits     int // tickets filed in acme as pieces of another
		zenPlain   int
		backdate   int // acme plain tickets created before the window
		wantFiled  int
		wantSplits int
		wantRate   float64
	}{
		{"no splits is zero", "acme", 3, 0, 0, 0, 3, 0, 0},
		{"no tickets is zero", "acme", 0, 0, 0, 0, 0, 0, 0},
		{"half split", "acme", 2, 2, 0, 0, 4, 2, 0.5},
		{"project filter excludes others", "acme", 1, 1, 5, 0, 2, 1, 0.5},
		{"all projects", "", 1, 1, 2, 0, 4, 1, 0.25},
		{"window excludes older tickets", "acme", 3, 1, 0, 2, 2, 1, 0.5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestDB(t)
			newProjects(t, "acme", "zen")
			parents := map[string]string{}
			for _, p := range []string{"acme", "zen"} {
				id, err := Add("parent", "", 1, p, nil)
				if err != nil {
					t.Fatalf("Add parent: %v", err)
				}
				// The parent predates the window so it does not count.
				if _, err := db.Exec(`UPDATE tickets SET created_at = ? WHERE id = ?`, old, id); err != nil {
					t.Fatalf("backdate parent: %v", err)
				}
				parents[p] = id
			}
			for i := 0; i < tt.plain; i++ {
				id, err := Add("plain", "", 1, "acme", nil)
				if err != nil {
					t.Fatalf("Add: %v", err)
				}
				if i < tt.backdate {
					if _, err := db.Exec(`UPDATE tickets SET created_at = ? WHERE id = ?`, old, id); err != nil {
						t.Fatalf("backdate: %v", err)
					}
				}
			}
			for i := 0; i < tt.splits; i++ {
				parent := parents["acme"]
				if _, err := AddSplit("piece", "", 1, "acme", nil, &parent); err != nil {
					t.Fatalf("AddSplit: %v", err)
				}
			}
			for i := 0; i < tt.zenPlain; i++ {
				if _, err := Add("zen", "", 1, "zen", nil); err != nil {
					t.Fatalf("Add zen: %v", err)
				}
			}

			stats, err := BuildStats(StatsQuery{Project: tt.project, Since: time.Now().UTC().Add(-24 * time.Hour)})
			if err != nil {
				t.Fatalf("BuildStats: %v", err)
			}
			got := stats.Total
			if got.Filed != tt.wantFiled || got.Splits != tt.wantSplits || got.SplitRate != tt.wantRate {
				t.Errorf("filed/splits/rate = %d/%d/%v, want %d/%d/%v",
					got.Filed, got.Splits, got.SplitRate, tt.wantFiled, tt.wantSplits, tt.wantRate)
			}
		})
	}
}

func TestBuildStatsEstimates(t *testing.T) {
	type tk struct {
		project   string
		status    string
		estimated any // nil for NULL
		actual    any
		old       bool // created before the window
	}
	tests := []struct {
		name         string
		project      string
		tickets      []tk
		wantMedian   float64
		wantOver     float64
		wantEligible int
		wantSkipped  int
	}{
		{"odd count", "acme", []tk{{"acme", "done", 100, 100, false}, {"acme", "done", 100, 200, false}, {"acme", "done", 100, 300, false}}, 2, 1.0 / 3, 3, 0},
		{"even count averages middle", "acme", []tk{{"acme", "done", 100, 100, false}, {"acme", "done", 100, 150, false}}, 1.25, 0, 2, 0},
		{"missing values and zero estimate are skipped", "acme", []tk{{"acme", "done", nil, 50, false}, {"acme", "done", 100, nil, false}, {"acme", "done", 0, 50, false}, {"acme", "done", 100, 100, false}}, 1, 0, 1, 3},
		{"no eligible tickets is zero", "acme", []tk{{"acme", "done", nil, nil, false}}, 0, 0, 0, 1},
		{"no tickets is zero", "acme", nil, 0, 0, 0, 0},
		{"not done is ignored", "acme", []tk{{"acme", "open", 100, 500, false}}, 0, 0, 0, 0},
		{"project filter", "acme", []tk{{"acme", "done", 100, 100, false}, {"zen", "done", 100, 500, false}}, 1, 0, 1, 0},
		{"all projects", "", []tk{{"acme", "done", 100, 100, false}, {"zen", "done", 100, 500, false}}, 3, 0.5, 2, 0},
		{"window excludes older tickets", "acme", []tk{{"acme", "done", 100, 100, false}, {"acme", "done", 100, 500, true}}, 1, 0, 1, 0},
	}
	old := time.Now().UTC().Add(-48 * time.Hour).Format("2006-01-02 15:04:05")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestDB(t)
			newProjects(t, "acme", "zen")
			for _, k := range tt.tickets {
				id, err := Add("t", "", 1, k.project, nil)
				if err != nil {
					t.Fatalf("Add: %v", err)
				}
				created := time.Now().UTC().Format("2006-01-02 15:04:05")
				if k.old {
					created = old
				}
				if _, err := db.Exec(`UPDATE tickets SET status = ?, estimated_lines = ?, actual_lines = ?, created_at = ? WHERE id = ?`,
					k.status, k.estimated, k.actual, created, id); err != nil {
					t.Fatalf("set ticket: %v", err)
				}
			}
			stats, err := BuildStats(StatsQuery{Project: tt.project, Since: time.Now().UTC().Add(-24 * time.Hour)})
			if err != nil {
				t.Fatalf("BuildStats: %v", err)
			}
			g := stats.Total
			if math.Abs(g.EstimateRatioMedian-tt.wantMedian) > 1e-9 || math.Abs(g.Over2xShare-tt.wantOver) > 1e-9 ||
				g.EstimateEligible != tt.wantEligible || g.EstimateSkipped != tt.wantSkipped {
				t.Errorf("median/over/eligible/skipped = %v/%v/%d/%d, want %v/%v/%d/%d",
					g.EstimateRatioMedian, g.Over2xShare, g.EstimateEligible, g.EstimateSkipped,
					tt.wantMedian, tt.wantOver, tt.wantEligible, tt.wantSkipped)
			}
		})
	}
}
