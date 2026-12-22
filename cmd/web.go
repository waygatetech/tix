package cmd

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/waygatetech/tix/internal/tix"
)

var webPort int

// webGlobal makes the server ignore a repo-local database. The installed agent
// always passes it; a person running `tix web` in a repo usually means that
// repo's backlog, so it stays off by default.
var webGlobal bool

// webDefaultPort is the port both the foreground server and the installed agent
// use, so the URL is the same either way. 8080 is too popular to claim for a
// service that is meant to sit there for months.
const webDefaultPort = 7433

// tix web is the one view a per-repo tracker cannot offer: every project's
// backlog on one page, because every project lives in one database. It stays
// bound to loopback. Reads are open to anything that can reach it; writes are
// guarded by requireWebWrite.
var webCmd = &cobra.Command{
	Use:   "web",
	Short: "Serve a cross-project dashboard of every ticket",
	// PreRunE rather than PersistentPreRunE: install, uninstall, and status
	// manage a launchd job and have no reason to open a database.
	PreRunE: func(cmd *cobra.Command, args []string) error {
		if webGlobal {
			return initDBWithoutRepoLookup(cmd, args)
		}
		return initDB(cmd, args)
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		if webPort < 1 || webPort > 65535 {
			return fmt.Errorf("port %d is out of range", webPort)
		}
		token, err := loadWebToken(cmd.Context())
		if err != nil {
			return err
		}
		listeners, err := listenLoopback(cmd.Context(), webPort)
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "tix web running at http://localhost:%d\n", webPort)
		fmt.Fprintf(cmd.OutOrStdout(), "to make changes from the browser, run: tix web open --port %d\n", webPort)

		server := &http.Server{Handler: newWebMux(token, webPort)}
		failed := make(chan error, len(listeners))
		for _, listener := range listeners {
			go func() { failed <- server.Serve(listener) }()
		}
		return fmt.Errorf("serving dashboard: %w", errors.Join(<-failed, server.Close()))
	},
}

// newWebMux wires the dashboard routes for a server on the given port.
func newWebMux(token string, port int) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", webHandler)
	mux.HandleFunc("/api/dashboard", webAPIHandler)
	mux.HandleFunc("GET /metrics", webMetricsHandler)
	mux.HandleFunc("POST /api/tickets", requireWebWrite(token, port, webCreateTicketHandler))
	mux.HandleFunc("PATCH /api/tickets/{id}", requireWebWrite(token, port, webEditTicketHandler))
	return mux
}

func init() {
	webCmd.Flags().IntVar(&webPort, "port", webDefaultPort, "port to serve on")
	webCmd.Flags().BoolVar(&webGlobal, "global", false, "serve the global database, ignoring any repo-local one")
	webCmd.AddCommand(newWebOpenCmd())
	rootCmd.AddCommand(webCmd)
}

//go:embed web.html metrics.html
var webFS embed.FS

var webTemplate = template.Must(template.New("web.html").Funcs(template.FuncMap{
	"label":       webLabel,
	"statusClass": webStatusClass,
}).ParseFS(webFS, "web.html"))

var metricsTemplate = template.Must(template.New("metrics.html").Funcs(template.FuncMap{
	"hours":     hours,
	"perTicket": perTicket,
}).ParseFS(webFS, "metrics.html"))

// metricsPage is tix stats --by week plus one sparkline per headline metric.
type metricsPage struct {
	Stats  tix.Stats
	Since  string
	Trends []metricsTrend
}

type metricsTrend struct {
	Label  string
	Last   string
	Points string
}

// webMetricsHandler renders weekly workflow outcomes, so a hook or reviewer
// change shows up as a bend in the trend lines.
func webMetricsHandler(w http.ResponseWriter, r *http.Request) {
	since := r.URL.Query().Get("since")
	if since == "" {
		since = "12w"
	}
	window, err := parseSince(since)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	stats, err := tix.BuildStats(tix.StatsQuery{
		Project: r.URL.Query().Get("project"),
		Since:   time.Now().UTC().Add(-window),
		By:      tix.StatsByWeek,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	series := []struct {
		label  string
		format string
		value  func(tix.StatsGroup) float64
	}{
		{"Done per week", "%.0f", func(g tix.StatsGroup) float64 { return float64(g.Done) }},
		{"Cycle time p50 (h)", "%.1f", func(g tix.StatsGroup) float64 { return deref(g.CycleP50Hours) }},
		{"Done failures per ticket", "%.2f", func(g tix.StatsGroup) float64 { return g.FailuresPerTicket }},
		{"Blocking findings per ticket", "%.2f", func(g tix.StatsGroup) float64 { return deref(g.BlockingPerTicket) }},
		{"Rejects + reopens + reverts", "%.0f", func(g tix.StatsGroup) float64 { return float64(g.Rejects + g.Reopens + g.Reverts) }},
		{"Awaiting review (h)", "%.1f", func(g tix.StatsGroup) float64 { return g.AwaitingReviewHours }},
		{"Review queue depth", "%.0f", func(g tix.StatsGroup) float64 { return deref(intFloat(g.QueueDepth)) }},
	}
	page := metricsPage{Stats: stats, Since: since}
	for _, s := range series {
		values := make([]float64, len(stats.Groups))
		for i, g := range stats.Groups {
			values[i] = s.value(g)
		}
		trend := metricsTrend{Label: s.label, Points: sparkline(values)}
		if len(values) > 0 {
			trend.Last = fmt.Sprintf(s.format, values[len(values)-1])
		}
		page.Trends = append(page.Trends, trend)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := metricsTemplate.Execute(w, page); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func deref(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

func intFloat(v *int) *float64 {
	if v == nil {
		return nil
	}
	f := float64(*v)
	return &f
}

// sparkline maps values onto the template's 100x32 viewBox, highest at the top.
func sparkline(values []float64) string {
	peak := 0.0
	for _, v := range values {
		peak = max(peak, v)
	}
	points := make([]string, len(values))
	for i, v := range values {
		x := 50.0
		if len(values) > 1 {
			x = float64(i) * 100 / float64(len(values)-1)
		}
		y := 30.0
		if peak > 0 {
			y = 30 - v/peak*28
		}
		points[i] = fmt.Sprintf("%.1f,%.1f", x, y)
	}
	return strings.Join(points, " ")
}

// webPage is the dashboard plus the page-level context that is not per-project.
type webPage struct {
	tix.Dashboard
	DBPath string
}

// webLabel renders a status for people rather than for SQL.
func webLabel(status string) string {
	return strings.ReplaceAll(status, "_", " ")
}

// webStatusClass maps a status to the class the stylesheet knows, so a status
// this build has never heard of still gets a readable pill instead of an
// unstyled one.
func webStatusClass(status string) string {
	switch status {
	case "open", "in_progress", "done":
		return status
	}
	return "other"
}

// webDashboardFilter reads the status filter from ?status=open,in_progress. An
// empty value means every status. Without the parameter the page hides finished
// work, which is its resting state, while the JSON view returns everything so a
// script that never heard of the filter keeps getting the whole backlog.
func webDashboardFilter(r *http.Request, hideDoneByDefault bool) tix.DashboardFilter {
	query := r.URL.Query()
	if !query.Has("status") {
		if hideDoneByDefault {
			return tix.DashboardFilter{Exclude: []string{"done"}}
		}
		return tix.DashboardFilter{}
	}
	var statuses []string
	for status := range strings.SplitSeq(query.Get("status"), ",") {
		if status = strings.TrimSpace(status); status != "" {
			statuses = append(statuses, status)
		}
	}
	return tix.DashboardFilter{Statuses: statuses}
}

func webHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	board, err := tix.BuildDashboard(webDashboardFilter(r, true))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := webTemplate.Execute(w, webPage{Dashboard: board, DBPath: tix.DBPath()}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// webAPIHandler serves the same view as JSON. The page polls it to notice that
// a CLI command changed the backlog underneath an open tab, and it is the
// obvious thing to curl if you want the whole picture in a script.
func webAPIHandler(w http.ResponseWriter, r *http.Request) {
	board, err := tix.BuildDashboard(webDashboardFilter(r, false))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(board); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// webNewTicketRequest is the body of a create request. Priority and body are
// optional the same way `tix add` treats them.
type webNewTicketRequest struct {
	Title    string  `json:"title"`
	Body     string  `json:"body"`
	Priority int     `json:"priority"`
	Project  string  `json:"project"`
	ParentID *string `json:"parent_id,omitempty"`
}

// webCreateTicketHandler backs the dashboard's "new ticket" form with the same
// path `tix add` takes, so a ticket made from the browser behaves exactly like
// one made from the CLI — project resolution, parent checks, ordering all
// included.
func webCreateTicketHandler(w http.ResponseWriter, r *http.Request) {
	var req webNewTicketRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		http.Error(w, "title is required", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Project) == "" {
		http.Error(w, "project is required", http.StatusBadRequest)
		return
	}

	id, err := tix.Add(req.Title, req.Body, req.Priority, req.Project, req.ParentID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ticket, err := tix.Show(id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(ticket)
}

// webEditTicketRequest is the body of an edit request. Every field is a
// pointer so an absent field leaves that column untouched, matching
// tix.EditOptions.
type webEditTicketRequest struct {
	Title       *string `json:"title"`
	Body        *string `json:"body"`
	Status      *string `json:"status"`
	Priority    *int    `json:"priority"`
	Project     *string `json:"project"`
	ParentID    *string `json:"parent_id"`
	ClearParent bool    `json:"clear_parent"`
}

// webEditTicketHandler backs inline edits made from an expanded ticket row.
func webEditTicketHandler(w http.ResponseWriter, r *http.Request) {
	id, err := tix.ResolveRef(r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var req webEditTicketRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	ticket, err := tix.Edit(id, tix.EditOptions{
		Title:       req.Title,
		Body:        req.Body,
		Status:      req.Status,
		Priority:    req.Priority,
		Project:     req.Project,
		ParentID:    req.ParentID,
		ClearParent: req.ClearParent,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(ticket)
}
