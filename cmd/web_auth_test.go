package cmd

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/waygatetech/tix/internal/tix"
)

func TestWebWriteChecks(t *testing.T) {
	setupWebDB(t)
	if _, err := tix.CreateProject(tix.Project{Name: "acme"}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	id, err := tix.Add("original", "", 0, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}

	good := "Bearer " + webTestToken()
	tests := []struct {
		name        string
		host        string
		origin      string
		contentType string
		auth        string
		want        int
	}{
		{"command line", "localhost:7433", "", "application/json", good, 0},
		{"browser", "tix.local:7433", "http://tix.local:7433", "application/json; charset=utf-8", good, 0},
		{"ipv4", "127.0.0.1:7433", "http://127.0.0.1:7433", "application/json", good, 0},
		{"ipv6", "[::1]:7433", "http://[::1]:7433", "application/json", good, 0},
		{"no token", "localhost:7433", "", "application/json", "", http.StatusUnauthorized},
		{"wrong token", "localhost:7433", "", "application/json", "Bearer nope", http.StatusUnauthorized},
		{"cross-origin text/plain", "localhost:7433", "http://evil.example", "text/plain", "", http.StatusForbidden},
		{"text/plain", "localhost:7433", "", "text/plain", good, http.StatusUnsupportedMediaType},
		{"no content type", "localhost:7433", "", "", good, http.StatusUnsupportedMediaType},
		{"forged host", "evil.example:7433", "", "application/json", good, http.StatusForbidden},
		{"wrong port", "localhost:9999", "", "application/json", good, http.StatusForbidden},
		{"other local origin", "localhost:7433", "http://localhost:9999", "application/json", good, http.StatusForbidden},
		{"null origin", "localhost:7433", "null", "application/json", good, http.StatusForbidden},
	}
	routes := []struct {
		method, target, body string
		ok                   int
	}{
		{http.MethodPost, "/api/tickets", `{"title":"new","project":"acme"}`, http.StatusCreated},
		{http.MethodPatch, "/api/tickets/" + id, `{"title":"changed"}`, http.StatusOK},
	}

	mux := webTestMux()
	for _, tt := range tests {
		for _, route := range routes {
			t.Run(tt.name+" "+route.method, func(t *testing.T) {
				before := get(t, webAPIHandler, "/api/dashboard").Body.String()

				req := httptest.NewRequest(route.method, route.target, strings.NewReader(route.body))
				req.Host = tt.host
				for header, value := range map[string]string{"Origin": tt.origin, "Content-Type": tt.contentType, "Authorization": tt.auth} {
					if value != "" {
						req.Header.Set(header, value)
					}
				}
				recorder := httptest.NewRecorder()
				mux.ServeHTTP(recorder, req)

				want := tt.want
				if want == 0 {
					want = route.ok
				}
				if recorder.Code != want {
					t.Fatalf("status = %d, want %d: %s", recorder.Code, want, recorder.Body)
				}
				if tt.want != 0 && get(t, webAPIHandler, "/api/dashboard").Body.String() != before {
					t.Error("rejected write changed the backlog")
				}
			})
		}
	}
}

func TestWebResponsesNeverContainTheToken(t *testing.T) {
	setupWebDB(t)
	t.Setenv("HOME", t.TempDir())
	token, err := loadWebToken(context.Background())
	if err != nil {
		t.Fatalf("loadWebToken: %v", err)
	}
	mux := newWebMux(token, webDefaultPort)

	for _, target := range []string{"/", "/api/dashboard", "/metrics"} {
		t.Run(target, func(t *testing.T) {
			if body := do(t, mux, http.MethodGet, target, nil).Body.String(); strings.Contains(body, token) {
				t.Error("response contains the token")
			}
		})
	}
}

func TestLoadWebToken(t *testing.T) {
	valid := strings.Repeat("0f", webTokenBytes)
	tests := []struct {
		name     string
		existing string
		want     string
		wantErr  bool
	}{
		{name: "generated on first use"},
		{name: "existing is kept and tightened", existing: valid + "\n", want: valid},
		{name: "malformed is refused", existing: "short\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			path := filepath.Join(home, ".tix", "web-token")
			if tt.existing != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatalf("MkdirAll: %v", err)
				}
				if err := os.WriteFile(path, []byte(tt.existing), 0o644); err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
			}

			token, err := loadWebToken(context.Background())
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if len(token) != 2*webTokenBytes || (tt.want != "" && token != tt.want) {
				t.Errorf("token = %q", token)
			}
			again, err := loadWebToken(context.Background())
			if err != nil || again != token {
				t.Errorf("second load = %q, %v; want the same token", again, err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("Stat: %v", err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("mode = %o, want 600", info.Mode().Perm())
			}
		})
	}
}

// The opener is given only the returned path, so the token has to be in the
// file and not in the name.
func TestWriteWebOpenFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path, err := writeWebOpenFile(context.Background(), "localhost", 9000)
	if err != nil {
		t.Fatalf("writeWebOpenFile: %v", err)
	}
	token, err := loadWebToken(context.Background())
	if err != nil {
		t.Fatalf("loadWebToken: %v", err)
	}
	page, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if want := "url=http://localhost:9000/#token=" + token; !strings.Contains(string(page), want) {
		t.Errorf("page does not forward to the dashboard: %s", page)
	}
	if strings.Contains(path, token) {
		t.Error("path contains the token")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
}

func TestListenLoopbackRefusesAHeldAddress(t *testing.T) {
	for _, address := range []string{"127.0.0.1:0", "[::1]:0"} {
		t.Run(address, func(t *testing.T) {
			held, err := net.Listen("tcp", address)
			if err != nil {
				t.Skipf("address family unavailable: %v", err)
			}
			defer held.Close()
			_, portText, err := net.SplitHostPort(held.Addr().String())
			if err != nil {
				t.Fatalf("SplitHostPort: %v", err)
			}
			port, err := strconv.Atoi(portText)
			if err != nil {
				t.Fatalf("Atoi: %v", err)
			}

			listeners, err := listenLoopback(context.Background(), port)
			if err == nil {
				for _, listener := range listeners {
					listener.Close()
				}
				t.Fatal("listened although another process holds an address")
			}
		})
	}
}
