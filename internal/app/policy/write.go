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

// Save stores p as revision base+1, without comments and keys that Combine does
// not know. It returns domain.ErrPolicyConflict if the policy has moved past
// base, and ErrNoteTooLong for an overlong note.
func Save(ctx context.Context, store domain.PolicyStore, p *Policy, base int64, createdBy, note string) (*domain.PolicyRevision, error) {
	data, err := p.Canonical()
	if err != nil {
		return nil, err
	}
	return SaveSource(ctx, store, data, &domain.PolicyRevision{Revision: base + 1, CreatedBy: createdBy, Note: note})
}

// SaveSource stores source, a valid policy document, as revision rev, whose other
// fields the caller sets. Its errors are those of Save.
func SaveSource(ctx context.Context, store domain.PolicyStore, source []byte, rev *domain.PolicyRevision) (*domain.PolicyRevision, error) {
	if err := CheckNote(rev.Note); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(source)
	rev.PolicyJSON, rev.SHA256 = string(source), hex.EncodeToString(sum[:])
	if err := store.CreatePolicyRevision(ctx, rev); err != nil {
		return nil, fmt.Errorf("save policy revision %d: %w", rev.Revision, err)
	}
	return rev, nil
}
