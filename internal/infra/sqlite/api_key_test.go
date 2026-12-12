package sqlite

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestAPIKeyStore(t *testing.T) {
	s := mustOpen(t)
	ctx := context.Background()

	ident, err := s.UpsertIdentity(ctx, "user-1", "alice", "Alice", domain.IdentityTypeUser)
	if err != nil {
		t.Fatalf("UpsertIdentity: %v", err)
	}

	exp := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	created, err := s.CreateAPIKey(ctx, &domain.APIKey{
		IdentityID: ident.ID,
		Name:       "ci-token",
		KeyPrefix:  "cbk_abcdefgh",
		KeyHash:    "deadbeef",
		Scopes:     []string{"repo:read", "repo:write"},
		ExpiresAt:  &exp,
	})
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	if created.ID == 0 || created.Name != "ci-token" {
		t.Fatalf("unexpected created key: %+v", created)
	}

	gotKey, gotIdent, err := s.GetAPIKeyByHash(ctx, "deadbeef")
	if err != nil {
		t.Fatalf("GetAPIKeyByHash: %v", err)
	}
	if gotIdent.Username != "alice" || !slices.Equal(gotKey.Scopes, []string{"repo:read", "repo:write"}) {
		t.Fatalf("unexpected lookup result: key=%+v ident=%+v", gotKey, gotIdent)
	}
	if gotKey.ExpiresAt == nil {
		t.Fatal("expected ExpiresAt to be set")
	}

	if err := s.TouchAPIKeyLastUsed(ctx, created.ID); err != nil {
		t.Fatalf("TouchAPIKeyLastUsed: %v", err)
	}

	keys, err := s.ListAPIKeysByIdentity(ctx, ident.ID)
	if err != nil {
		t.Fatalf("ListAPIKeysByIdentity: %v", err)
	}
	if len(keys) != 1 || keys[0].LastUsedAt == nil || keys[0].RevokedAt != nil {
		t.Fatalf("unexpected listed keys: %+v", keys)
	}

	if err := s.RevokeAPIKey(ctx, ident.ID, created.ID); err != nil {
		t.Fatalf("RevokeAPIKey: %v", err)
	}
	if err := s.RevokeAPIKey(ctx, ident.ID, created.ID); !errors.Is(err, domain.ErrAPIKeyNotFound) {
		t.Fatalf("second RevokeAPIKey = %v, want ErrAPIKeyNotFound", err)
	}

	revokedKey, _, err := s.GetAPIKeyByHash(ctx, "deadbeef")
	if err != nil {
		t.Fatalf("GetAPIKeyByHash after revoke: %v", err)
	}
	if revokedKey.RevokedAt == nil {
		t.Fatal("expected RevokedAt to be set")
	}

	if _, _, err := s.GetAPIKeyByHash(ctx, "missing"); !errors.Is(err, domain.ErrAPIKeyNotFound) {
		t.Fatalf("GetAPIKeyByHash missing = %v, want ErrAPIKeyNotFound", err)
	}
}
