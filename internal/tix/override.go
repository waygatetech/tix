package tix

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// SecretHash supplies the SHA-256 of the override secret.
type SecretHash interface {
	Hash() ([]byte, error)
}

// RootHashFile is a file holding the hex SHA-256 of the override secret, as
// printed by shasum -a 256. It is trusted only when root owns it and every
// directory above it, and the caller can write none of them.
type RootHashFile string

// Hash reads the hash after checking that the caller could not have changed it.
func (f RootHashFile) Hash() ([]byte, error) {
	path, err := filepath.EvalSymlinks(string(f))
	if err != nil {
		return nil, fmt.Errorf("finding override hash file %s: %w", f, err)
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolving override hash file %s: %w", f, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspecting override hash file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("override hash file %s is not a regular file", path)
	}
	for p := path; ; p = filepath.Dir(p) {
		if err := requireRootOnly(p); err != nil {
			return nil, fmt.Errorf("refusing override hash file %s: %w", path, err)
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading override hash file %s: %w", path, err)
	}
	fields := strings.Fields(string(content))
	if len(fields) == 0 {
		return nil, fmt.Errorf("override hash file %s is empty", path)
	}
	hash, err := hex.DecodeString(fields[0])
	if err != nil || len(hash) != sha256.Size {
		return nil, fmt.Errorf("override hash file %s does not start with a hex SHA-256", path)
	}
	return hash, nil
}

// requireRootOnly fails unless root owns path and the caller cannot write it.
func requireRootOnly(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspecting %s: %w", path, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot tell who owns %s", path)
	}
	if stat.Uid != 0 {
		return fmt.Errorf("%s is not owned by root", path)
	}
	// access also honors ACLs, which the mode bits do not show.
	err = unix.Access(path, unix.W_OK)
	if err == nil {
		return fmt.Errorf("%s is writable by you", path)
	}
	if !errors.Is(err, fs.ErrPermission) && !errors.Is(err, unix.EROFS) {
		return fmt.Errorf("checking whether %s is writable: %w", path, err)
	}
	return nil
}

type overrideEvent struct {
	Reason string `json:"reason"`
	User   string `json:"user"`
}

// Override closes id without any completion gate, for someone who knows the
// secret. It records who did it and why. It is attribution, not prevention:
// anyone who can write the database can still edit it directly.
func Override(ctx context.Context, id, reason, secret string, hash SecretHash) error {
	if strings.TrimSpace(reason) == "" {
		return errors.New("an override reason is required")
	}
	if secret == "" {
		return errors.New("the override secret is required")
	}
	ticket, err := Show(id)
	if err != nil {
		return err
	}
	if ticket.Status == "done" {
		return fmt.Errorf("ticket %s is already done", id)
	}
	want, err := hash.Hash()
	if err != nil {
		return fmt.Errorf("loading the override secret hash: %w", err)
	}
	got := sha256.Sum256([]byte(secret))
	if subtle.ConstantTimeCompare(got[:], want) != 1 {
		return errors.New("wrong override secret")
	}
	current, err := user.Current()
	if err != nil {
		return fmt.Errorf("identifying the OS user: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("overriding %s: %w", id, err)
	}
	return closeRecording(id, nil, nil, nil, &overrideEvent{Reason: reason, User: current.Username})
}
