package policy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Save stores p as revision base+1. It returns domain.ErrPolicyConflict if the
// policy has moved past base.
func Save(ctx context.Context, store domain.PolicyStore, p *Policy, base int64, createdBy, note string) (*domain.PolicyRevision, error) {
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
