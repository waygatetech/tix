package cmd

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// requireDarwin reports why the named command does nothing elsewhere. launchd is
// macOS's, and a systemd or Windows equivalent would be a different job file and
// loader, so tix declines rather than pretending.
func requireDarwin(command, otherwise string) error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("%s is macOS-only (launchd); on %s, %s", command, runtime.GOOS, otherwise)
	}
	return nil
}

func launchAgentPath(label string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding home directory: %w", err)
	}
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist"), nil
}

// launchDomain is the per-user domain, which is what keeps an agent a login
// agent rather than a system daemon.
func launchDomain() string {
	return fmt.Sprintf("gui/%d", os.Getuid())
}

// launchTarget names an agent to launchctl.
func launchTarget(label string) string {
	return launchDomain() + "/" + label
}

// launchAgentPlist renders a launchd job that runs args and logs to logPath.
// schedule is the plist XML saying when launchd should run it.
func launchAgentPlist(label string, args []string, schedule, logPath string) (string, error) {
	var body bytes.Buffer
	body.WriteString(xml.Header)
	body.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	body.WriteString("<plist version=\"1.0\">\n<dict>\n")

	write := func(indent, element, value string) error {
		fmt.Fprintf(&body, "%s<%s>", indent, element)
		if err := xml.EscapeText(&body, []byte(value)); err != nil {
			return fmt.Errorf("escaping %q: %w", value, err)
		}
		fmt.Fprintf(&body, "</%s>\n", element)
		return nil
	}
	writeString := func(key, value string) error {
		if err := write("\t", "key", key); err != nil {
			return err
		}
		return write("\t", "string", value)
	}

	if err := writeString("Label", label); err != nil {
		return "", err
	}
	body.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, arg := range args {
		if err := write("\t\t", "string", arg); err != nil {
			return "", err
		}
	}
	body.WriteString("\t</array>\n")
	body.WriteString(schedule)
	if err := writeString("StandardOutPath", logPath); err != nil {
		return "", err
	}
	if err := writeString("StandardErrorPath", logPath); err != nil {
		return "", err
	}

	body.WriteString("</dict>\n</plist>\n")
	return body.String(), nil
}

// launchAgentExec resolves the binary an agent should run. launchd needs a real
// path that survives a shell it will never start, and symlinks are resolved so
// that replacing a version-manager shim later does not silently repoint the
// running service.
func launchAgentExec() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return filepath.Abs(path)
}

// launchctlFunc runs a launchctl subcommand and returns its combined output.
// Tests pass a fake so they never touch the real launchd domain.
type launchctlFunc func(ctx context.Context, args ...string) (string, error)

func launchctlRun(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "launchctl", args...).CombinedOutput()
	return string(out), err
}
