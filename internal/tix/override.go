package tix

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"os/user"
	"strings"
)

// SecretHash supplies the SHA-256 of the override secret.
type SecretHash interface {
	Hash() ([]byte, error)
}

// RootHashFile is a file holding the hex SHA-256 of the override secret, as
// printed by shasum -a 256. It is trusted only when root owns it and every
// directory above it, and the caller can write none of them.
type RootHashFile string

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
