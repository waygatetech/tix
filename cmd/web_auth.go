package cmd

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
)

// Loopback is shared by every account on the machine, so reaching the server
// proves nothing about who is asking. Writes need a secret that only the owner
// can read from disk; the server never sends it to anyone.
const webTokenBytes = 32

// webFilePath names a file in ~/.tix, creating the directory if needed. It does
// not follow TIX_DB: the token belongs to the account, not to one database.
func webFilePath(name string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding home directory: %w", err)
	}
	dir := filepath.Join(home, ".tix")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("creating %s: %w", dir, err)
	}
	return filepath.Join(dir, name), nil
}

// writePrivateTemp writes content to a new 0600 file beside path and returns its
// name, so the caller can move it into place whole.
func writePrivateTemp(path, content string) (name string, err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".web-*")
	if err != nil {
		return "", fmt.Errorf("creating temporary file: %w", err)
	}
	_, writeErr := f.WriteString(content)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return "", errors.Join(fmt.Errorf("writing %s: %w", f.Name(), err), os.Remove(f.Name()))
	}
	return f.Name(), nil
}

// loadWebToken returns the write token, generating it on first use.
func loadWebToken(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("loading web token: %w", err)
	}
	path, err := webFilePath("web-token")
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		if err := createWebToken(path); err != nil {
			return "", err
		}
	}

	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("restricting %s: %w", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading web token: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if decoded, err := hex.DecodeString(token); err != nil || len(decoded) != webTokenBytes {
		return "", fmt.Errorf("web token in %s is malformed; delete it and restart tix web", path)
	}
	return token, nil
}

// createWebToken links a finished file into place, so a concurrent reader never
// sees a partial token and a concurrent writer never replaces one.
func createWebToken(path string) (err error) {
	secret := make([]byte, webTokenBytes)
	if _, err := rand.Read(secret); err != nil {
		return fmt.Errorf("generating web token: %w", err)
	}
	temp, err := writePrivateTemp(path, hex.EncodeToString(secret)+"\n")
	if err != nil {
		return err
	}
	defer func() {
		if removeErr := os.Remove(temp); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("removing temporary token: %w", removeErr))
		}
	}()
	if err := os.Link(temp, path); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("saving web token: %w", err)
	}
	return nil
}

// webAllowedHost reports whether a Host header names this server. Anything else
// is a browser that was pointed here under another name, as in DNS rebinding.
func webAllowedHost(host string, port int) bool {
	for _, name := range []string{"localhost", "127.0.0.1", "::1", webServiceHost} {
		if strings.EqualFold(host, net.JoinHostPort(name, strconv.Itoa(port))) {
			return true
		}
	}
	return false
}

// requireWebWrite guards a route that changes the database.
func requireWebWrite(token string, port int, next http.HandlerFunc) http.HandlerFunc {
	want := []byte("Bearer " + token)
	return func(w http.ResponseWriter, r *http.Request) {
		if !webAllowedHost(r.Host, port) {
			http.Error(w, "unexpected Host", http.StatusForbidden)
			return
		}
		// Command-line clients send no Origin; browsers always do on writes.
		if origin := r.Header.Get("Origin"); origin != "" && !strings.EqualFold(origin, "http://"+r.Host) {
			http.Error(w, "unexpected Origin", http.StatusForbidden)
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			http.Error(w, "missing or wrong token: run `tix web open`", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// listenLoopback takes the port on both loopback addresses. localhost resolves to
// either, so holding only one would let another account answer on the other and
// be handed the dashboard's origin, along with the token stored under it.
func listenLoopback(ctx context.Context, port int) ([]net.Listener, error) {
	var config net.ListenConfig
	var listeners []net.Listener
	for _, host := range []string{"127.0.0.1", "::1"} {
		listener, err := config.Listen(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		// A machine without this address family has nothing to hold.
		if errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT) {
			continue
		}
		if err != nil {
			for _, open := range listeners {
				err = errors.Join(err, open.Close())
			}
			return nil, fmt.Errorf("listening on %s port %d: %w", host, port, err)
		}
		listeners = append(listeners, listener)
	}
	if len(listeners) == 0 {
		return nil, fmt.Errorf("listening on port %d: no loopback address available", port)
	}
	return listeners, nil
}

// writeWebOpenFile writes a private page that forwards the browser to the
// dashboard. The token travels in the URL fragment, which is never sent to a
// server, and inside a file, because other accounts can read process arguments.
func writeWebOpenFile(ctx context.Context, host string, port int) (string, error) {
	token, err := loadWebToken(ctx)
	if err != nil {
		return "", err
	}
	path, err := webFilePath("web-open.html")
	if err != nil {
		return "", err
	}
	url := "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/#token=" + token
	page := fmt.Sprintf("<!DOCTYPE html>\n<meta charset=\"utf-8\">\n<meta http-equiv=\"refresh\" content=\"0; url=%s\">\n", url)
	temp, err := writePrivateTemp(path, page)
	if err != nil {
		return "", err
	}
	if err := os.Rename(temp, path); err != nil {
		return "", errors.Join(fmt.Errorf("saving %s: %w", path, err), os.Remove(temp))
	}
	return path, nil
}

// newWebOpenCmd builds `tix web open`.
func newWebOpenCmd() *cobra.Command {
	var port int
	var host string
	cmd := &cobra.Command{
		Use:   "open",
		Short: "Open the dashboard in a browser, allowed to make changes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			// The browser keeps the token per address, so prefer the name the
			// installed agent is bookmarked under.
			if host == "" {
				host = "localhost"
				if hostsConfigured() {
					host = webServiceHost
				}
			}
			if !webAllowedHost(net.JoinHostPort(host, strconv.Itoa(port)), port) {
				return fmt.Errorf("host %q is not one tix web accepts", host)
			}
			path, err := writeWebOpenFile(cmd.Context(), host, port)
			if err != nil {
				return err
			}
			opener := "xdg-open"
			if runtime.GOOS == "darwin" {
				opener = "open"
			}
			if err := exec.CommandContext(cmd.Context(), opener, path).Run(); err != nil {
				return fmt.Errorf("opening %s in a browser: %w", path, err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "opened %s\n", path)
			return nil
		},
	}
	cmd.Flags().IntVar(&port, "port", webDefaultPort, "port the dashboard is served on")
	cmd.Flags().StringVar(&host, "host", "", "address to open: localhost or "+webServiceHost+" (default: "+webServiceHost+" if set up)")
	return cmd
}
