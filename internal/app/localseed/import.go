package localseed

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	importedBy = "local-seed"
	ignoredMsg = "seed ignored: already initialized"
	// updateNote is the note of a policy revision that an update created.
	updateNote = "app gateway from a seed update"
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

// appGatewayCapabilities let a service read web bundles and act for the users it
// names, which includes loading and saving their app state.
var appGatewayCapabilities = []string{policy.CapBundleRead, policy.CapActForUser}

// personCapabilities returns every capability that is not global, without those that
// must be given on purpose.
func personCapabilities() []string {
	var out []string
	for c := range policy.KnownCapabilities {
		if !policy.IsGlobalCapability(c) && !policy.IsExplicitCapability(c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

// Apply imports the seed if the database has no policy yet. Afterwards
// the database always has one; without a valid seed it returns an error and
// saves nothing. If the database has a policy, only a seed marked as an update
// counts. One that cannot be applied is logged and saves nothing, so that it
// never keeps a working server from starting.
func Apply(ctx context.Context, store domain.Store, file domain.SeedFile, logger *log.Logger) error {
	latest, err := store.GetLatestPolicyRevisionNumber(ctx)
	if err != nil {
		return fmt.Errorf("read policy revision: %w", err)
	}
	if latest > 0 {
		applyUpdate(ctx, store, file, logger)
		return nil
	}

	s, err := load(file)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the database has no policy and there is no seed file at %s", file.Path())
	}
	if err == nil && s.Update {
		return fmt.Errorf("the seed file %s is an update, but this server is not set up yet: start it with a full seed file first", file.Path())
	}
	if err == nil {
		err = s.validate()
	}
	if err != nil {
		return fmt.Errorf("the database has no policy and the seed file %s cannot be used: %w", file.Path(), err)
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

// applyUpdate applies the seed to a server that is set up, if it is an
// update.
func applyUpdate(ctx context.Context, store domain.Store, file domain.SeedFile, logger *log.Logger) {
	s, err := load(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return
	case err != nil:
		logger.Info(ignoredMsg, "unreadable", err)
		return
	case !s.Update:
		logger.Info(ignoredMsg)
		return
	}
	applied := false
	if err = s.validateUpdate(); err == nil {
		err = store.Transaction(ctx, func(tx domain.Store) error {
			var err error
			applied, err = s.Identities[0].update(ctx, tx)
			return err
		})
	}
	switch {
	case err != nil:
		logger.Error("seed update refused, nothing was changed", "err", err)
	case applied:
		logger.Info("seed update applied")
	default:
		logger.Info("seed update ignored: its key was applied before")
	}
}

// update adds the app gateway ident, or replaces the key that a seed gave it. It
// reports false if the key was applied before. Revoked keys keep their row, so
// that also holds for a key that the owner removed.
func (ident seedIdentity) update(ctx context.Context, tx domain.Store) (bool, error) {
	hash := domain.HashAPIKey(ident.Keys[0])
	switch key, _, err := tx.GetAPIKeyByHash(ctx, hash); {
	case err == nil && key.IdentityID != ident.Username:
		return false, errors.New("the key belongs to another identity")
	case err == nil:
		return false, nil
	case !errors.Is(err, domain.ErrAPIKeyNotFound):
		return false, err
	}

	switch old, err := tx.GetIdentityByID(ctx, ident.Username); {
	case err == nil && old.Type == domain.IdentityTypeUser:
		return false, errors.New("the identity is a person")
	case err != nil && !errors.Is(err, domain.ErrIdentityNotFound):
		return false, err
	}
	if err := upsertIdentity(ctx, tx, ident.Username, ident.Username, ident.DisplayName, ident.Type); err != nil {
		return false, err
	}
	keys, err := tx.ListAPIKeysByIdentity(ctx, ident.Username)
	if err != nil {
		return false, err
	}
	for _, key := range keys {
		if key.Name != importedBy || key.RevokedAt != nil {
			continue
		}
		if err := tx.RevokeAPIKey(ctx, key.IdentityID, key.ID); err != nil {
			return false, fmt.Errorf("revoke the previous key: %w", err)
		}
	}
	if err := ident.createKey(ctx, tx, hash); err != nil {
		return false, err
	}
	return true, ident.allow(ctx, tx)
}

// allow adds the rule for ident to the current policy unless it is there.
func (ident seedIdentity) allow(ctx context.Context, tx domain.Store) error {
	rev, err := tx.GetLatestPolicyRevision(ctx)
	if err != nil {
		return fmt.Errorf("read the policy: %w", err)
	}
	pol, err := policy.Parse([]byte(rev.PolicyJSON))
	if err != nil {
		return fmt.Errorf("parse the policy: %w", err)
	}
	want := capabilitiesOf(ident.Role)
	for _, r := range pol.Combine {
		lacks := func(c string) bool { return !slices.Contains(r.Capabilities, c) }
		if r.Repo == "*" && len(r.Branches) == 0 && slices.Contains(r.Principals, ident.Username) && !slices.ContainsFunc(want, lacks) {
			return nil
		}
	}
	next := pol.Clone()
	next.Combine = append(next.Combine, policy.Rule{Repo: "*", Principals: []string{ident.Username}, Capabilities: want})
	source, _, err := pol.Update(next)
	if err != nil {
		return err
	}
	_, err = policy.SaveSource(ctx, tx, source, &domain.PolicyRevision{Revision: rev.Revision + 1, CreatedBy: importedBy, Note: updateNote})
	return err
}

func (ident seedIdentity) createKey(ctx context.Context, tx domain.Store, hash string) error {
	_, err := tx.CreateAPIKey(ctx, &domain.APIKey{
		IdentityID: ident.Username,
		Name:       importedBy,
		KeyPrefix:  domain.APIKeyPrefix, // no part of the key is kept
		KeyHash:    hash,
		Scopes:     capabilitiesOf(ident.Role),
	})
	return err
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
			if err := ident.createKey(ctx, tx, domain.HashAPIKey(key)); err != nil {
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
	switch {
	case role == roleAdmin:
		return adminCapabilities
	case isAppGateway(role):
		return appGatewayCapabilities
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
