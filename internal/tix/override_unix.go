//go:build unix

package tix

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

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
