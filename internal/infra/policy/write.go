package policy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

// MaxNoteLength bounds the note stored with a policy revision, in bytes.
const MaxNoteLength = 1024

// ErrNoteTooLong is returned for a revision note over MaxNoteLength.
var ErrNoteTooLong = fmt.Errorf("note is longer than %d bytes", MaxNoteLength)

// CheckNote returns ErrNoteTooLong if note is over MaxNoteLength.
func CheckNote(note string) error {
	if len(note) > MaxNoteLength {
		return ErrNoteTooLong
	}
	return nil
}

// Save stores p as revision base+1. It returns domain.ErrPolicyConflict if the
// policy has moved past base, and ErrNoteTooLong for an overlong note.
func Save(ctx context.Context, store domain.PolicyStore, p *Policy, base int64, createdBy, note string) (*domain.PolicyRevision, error) {
	if err := CheckNote(note); err != nil {
		return nil, err
	}
	data, err := p.Canonical()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	rev := &domain.PolicyRevision{
		Revision:   base + 1,
		PolicyJSON: string(data),
		SHA256:     hex.EncodeToString(sum[:]),
		CreatedBy:  createdBy,
		Note:       note,
	}
	if err := store.CreatePolicyRevision(ctx, rev); err != nil {
		return nil, fmt.Errorf("save policy revision %d: %w", rev.Revision, err)
	}
	return rev, nil
}
