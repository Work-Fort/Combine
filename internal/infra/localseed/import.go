package localseed

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

const (
	importedBy = "local-seed"
	ignoredMsg = "seed ignored: already initialized"
)

var errInitialized = errors.New("already initialized")

// workerCapabilities is what Pylon's seed schema lists for Combine under
// worker_scopes. Flow requests the same scopes for workers' keys.
var workerCapabilities = []string{"repo:read", "repo:write", "pr:read", "pr:write", "issue:read", "issue:write"}

// adminGroup is the protected policy group of administrators, such as
// Infrastructure. It starts empty.
const adminGroup = "admin"

// adminCapabilities is for services such as Flow, which creates workers' keys,
// checks their branches, and manages pull requests and linked issues.
var adminCapabilities = []string{policy.CapAgentKeyManage, "repo:read", "pr:read", "pr:write", "issue:read", "issue:write"}

// personCapabilities returns every capability that is not global.
func personCapabilities() []string {
	var out []string
	for c := range policy.KnownCapabilities {
		if !policy.IsGlobalCapability(c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

// Apply imports the seed at path if the database has no policy yet. Afterwards
// the database always has one; without a valid seed it returns an error and
// saves nothing.
func Apply(ctx context.Context, store domain.Store, path string, logger *log.Logger) error {
	latest, err := store.GetLatestPolicyRevisionNumber(ctx)
	if err != nil {
		return fmt.Errorf("read policy revision: %w", err)
	}
	if latest > 0 {
		if _, err := os.Lstat(path); err == nil {
			logger.Info(ignoredMsg)
		}
		return nil
	}

	s, err := load(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the database has no policy and there is no seed file at %s", path)
	}
	if err != nil {
		return fmt.Errorf("the database has no policy and the seed file %s cannot be used: %w", path, err)
	}
	err = store.Transaction(ctx, func(tx domain.Store) error { return s.save(ctx, tx) })
	if errors.Is(err, errInitialized) {
		logger.Info(ignoredMsg) // another process was faster
		return nil
	}
	if err != nil {
		return fmt.Errorf("import seed: %w", err)
	}
	logger.Info("seed imported", "identities", len(s.Identities)+1)
	return nil
}

func (s *seed) save(ctx context.Context, tx domain.Store) error {
	latest, err := tx.GetLatestPolicyRevisionNumber(ctx)
	if err != nil {
		return err
	}
	if latest > 0 {
		return errInitialized
	}
	pol, err := s.policy()
	if err != nil {
		return err
	}
	// First, so that of two processes importing at once one stops here.
	_, err = policy.Save(ctx, tx, pol, 0, importedBy, Schema)
	if errors.Is(err, domain.ErrPolicyConflict) {
		return errInitialized
	}
	if err != nil {
		return err
	}

	if err := upsertIdentity(ctx, tx, s.Human.Sub, s.Human.Username, s.Human.DisplayName, domain.IdentityTypeUser); err != nil {
		return fmt.Errorf("human: %w", err)
	}
	for i, ident := range s.Identities {
		if err := upsertIdentity(ctx, tx, ident.Username, ident.Username, ident.DisplayName, ident.Type); err != nil {
			return fmt.Errorf("identities[%d]: %w", i, err)
		}
		for j, key := range ident.Keys {
			if _, err := tx.CreateAPIKey(ctx, &domain.APIKey{
				IdentityID: ident.Username,
				Name:       importedBy,
				KeyPrefix:  auth.APIKeyPrefix, // no part of the key is kept
				KeyHash:    auth.HashAPIKey(key),
				Scopes:     capabilitiesOf(ident.Role),
			}); err != nil {
				return fmt.Errorf("identities[%d].keys[%d]: %w", i, j, err)
			}
		}
	}

	return domain.SaveLocalOIDC(ctx, tx, domain.LocalOIDC{Issuer: s.OIDC.Issuer, JWKSURL: s.OIDC.JWKSURL, Audience: s.OIDC.Audience})
}

// Owner returns the OIDC subject of the person the seed named, or "" if no seed
// was imported. The seed file is gone by then, but its import is always the
// first policy revision, and revisions never change.
func Owner(ctx context.Context, store domain.PolicyStore) (string, error) {
	rev, err := store.GetPolicyRevision(ctx, 1)
	if errors.Is(err, domain.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the seeded policy: %w", err)
	}
	if rev.CreatedBy != importedBy || rev.Note != Schema {
		return "", nil
	}
	pol, err := policy.Parse([]byte(rev.PolicyJSON))
	if err != nil {
		return "", fmt.Errorf("parse the seeded policy: %w", err)
	}
	if members := pol.Groups[policy.SuperAdminGroup]; len(members) == 1 {
		return members[0], nil
	}
	return "", nil
}

func upsertIdentity(ctx context.Context, tx domain.Store, id, username, displayName, identityType string) error {
	// The database may hold identities from before it had a policy.
	switch other, err := tx.GetIdentityByUsername(ctx, username); {
	case err == nil && other.ID != id:
		return errors.New("the database has another identity with this username")
	case err != nil && !errors.Is(err, domain.ErrIdentityNotFound):
		return err
	}
	// A person may have been renamed, but a machine's ID is its name.
	if identityType != domain.IdentityTypeUser {
		switch other, err := tx.GetIdentityByID(ctx, id); {
		case err == nil && other.Username != username:
			return errors.New("the database has another identity with this ID")
		case err != nil && !errors.Is(err, domain.ErrIdentityNotFound):
			return err
		}
	}
	if displayName == "" {
		displayName = username
	}
	_, err := tx.UpsertIdentity(ctx, id, username, displayName, identityType)
	return err
}

// capabilitiesOf maps the role of a seeded identity.
func capabilitiesOf(role string) []string {
	if role == roleAdmin {
		return adminCapabilities
	}
	return workerCapabilities
}

func (s *seed) policy() (*policy.Policy, error) {
	rule := func(capabilities []string, principals ...string) policy.Rule {
		return policy.Rule{Repo: "*", Principals: principals, Capabilities: capabilities}
	}
	doc := &policy.Policy{
		Groups: map[string][]string{policy.SuperAdminGroup: {s.Human.Sub}, adminGroup: {}},
		Combine: []policy.Rule{
			// Super admin rights need an OIDC sign-in. This covers the
			// person's SSH and API keys.
			rule(personCapabilities(), s.Human.Sub),
			// Admins manage the forge settings of every repository.
			rule([]string{policy.CapRepoForgeAdmin}, "group:"+adminGroup),
			rule(workerCapabilities, s.WorkerPolicy.PrincipalPrefix+"*"),
		},
	}
	for _, ident := range s.Identities {
		doc.Combine = append(doc.Combine, rule(capabilitiesOf(ident.Role), ident.Username))
	}

	data, err := doc.Canonical()
	if err != nil {
		return nil, err
	}
	pol, err := policy.Parse(data)
	if err != nil {
		return nil, errors.New("the resulting policy is invalid")
	}
	if len(pol.WildcardWarnings()) > 0 {
		return nil, errors.New("the resulting policy has invalid principals")
	}
	return pol, nil
}
