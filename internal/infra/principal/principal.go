// Package principal connects verified credentials to stored identities, and
// decides what their usernames may match in the policy.
//
// An identity's ID is the OIDC subject of a person, or the name of an agent or
// service. People may be able to edit their username at the issuer, so it must
// never stand for someone else's ID or username, and an ID always wins over a
// username.
package principal

import (
	"context"
	"errors"
	"fmt"

	"charm.land/log/v2"
	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// ErrNameTaken is returned when the name in a credential belongs to another
// identity.
var ErrNameTaken = errors.New("username belongs to another identity")

func nameTaken(name string) error {
	return fmt.Errorf("%w: %q; change it at the identity provider or ask an administrator", ErrNameTaken, name)
}

// find returns nil if lookup finds nothing.
func find(ctx context.Context, lookup func(context.Context, string) (*domain.Identity, error), key string) (*domain.Identity, error) {
	ident, err := lookup(ctx, key)
	if errors.Is(err, domain.ErrIdentityNotFound) {
		return nil, nil
	}
	return ident, err
}

// Trust qualifies the stored username of ident, for credentials that say
// nothing about it themselves, such as API keys and SSH keys.
func Trust(ctx context.Context, store domain.IdentityStore, ident *domain.Identity) (domain.NameTrust, error) {
	if ownName(ident) {
		return domain.NameVouched, nil
	}
	other, err := find(ctx, store.GetIdentityByID, ident.Username)
	if err != nil {
		return domain.NameForeign, err
	}
	if other != nil {
		return domain.NameForeign, nil
	}
	return domain.NameClaimed, nil
}

// ownName reports whether the username of ident is its own beyond doubt. The
// stored type alone doesn't prove much: SSH certificates of agents are stored as
// users, and people's ID tokens used to be stored as services.
func ownName(ident *domain.Identity) bool {
	return ident.ID == ident.Username || ident.Type == domain.IdentityTypeAgent
}

// SignIn stores the holder of a verified OIDC token and returns the stored
// identity with id completed. It returns ErrNameTaken if the token's username
// belongs to another identity.
func SignIn(ctx context.Context, store domain.Store, id domain.Caller) (*domain.Identity, domain.Caller, error) {
	id, err := resolve(ctx, store, id)
	if err != nil {
		if errors.Is(err, ErrNameTaken) {
			log.FromContext(ctx).Warn("refused OIDC sign-in", "subject", id.Subject, "err", err)
		}
		return nil, id, err
	}
	identityType := id.Type
	if identityType == "" {
		identityType = domain.IdentityTypeUser
	}
	if id.Username == id.Subject {
		if err := releaseName(ctx, store, id.Subject); err != nil {
			return nil, id, err
		}
	}
	ident, err := store.UpsertIdentity(ctx, id.Subject, id.Username, id.Name, identityType)
	if errors.Is(err, domain.ErrAlreadyExists) { // taken since resolve
		err = nameTaken(id.Username)
	}
	return ident, id, err
}

// resolve completes an OIDC identity from the store, without changing it.
func resolve(ctx context.Context, store domain.Store, id domain.Caller) (domain.Caller, error) {
	stored, err := find(ctx, store.GetIdentityByID, id.Subject)
	if err != nil {
		return id, err
	}
	// Until a token names its holder, the username is the ID.
	named := stored != nil && stored.Username != stored.ID

	keep := id.Username == "" || named && id.Username == id.Subject
	if !keep {
		for _, lookup := range []func(context.Context, string) (*domain.Identity, error){
			store.GetIdentityByID, store.GetIdentityByUsername,
		} {
			switch other, err := find(ctx, lookup, id.Username); {
			case err != nil:
				return id, err
			case other != nil && other.ID != id.Subject:
				return id, nameTaken(id.Username)
			}
		}
		// The policy may mean an agent that has not connected yet, so nobody
		// gets such a name by changing theirs.
		if named && id.Username != stored.Username && id.NameTrust != domain.NameVouched && policy.ActiveFromContext(ctx).Mentions(id.Username) {
			log.FromContext(ctx).Warn("ignoring a changed username that the policy already names; use the subject in the policy instead",
				"subject", id.Subject, "username", id.Username, "kept", stored.Username)
			keep = true
		}
	}

	if keep {
		if stored == nil {
			stored = &domain.Identity{ID: id.Subject, Username: id.Subject, Type: id.Type}
		}
		id.Username = stored.Username
		if id.Name == "" {
			id.Name = stored.DisplayName
		}
		id.NameTrust, err = Trust(ctx, store, &domain.Identity{ID: id.Subject, Username: id.Username, Type: id.Type})
		if err != nil {
			return id, err
		}
	}
	if id.Name == "" {
		id.Name = id.Username
	}
	return id, nil
}

// releaseName takes the username name away from anyone whose ID it is not, so
// that the identity with that ID can use it. Agents keep theirs, since they
// cannot pick it.
func releaseName(ctx context.Context, store domain.Store, name string) error {
	// Checked first because this is rare, and a transaction takes a lock.
	if holder, err := find(ctx, store.GetIdentityByUsername, name); err != nil || holder == nil || holder.ID == name {
		return err
	}
	return store.Transaction(ctx, func(tx domain.Store) error {
		holder, err := find(ctx, tx.GetIdentityByUsername, name)
		if err != nil || holder == nil || holder.ID == name {
			return err
		}
		if holder.Type == domain.IdentityTypeAgent {
			return nameTaken(name)
		}
		log.FromContext(ctx).Warn("taking a username away from an identity because it is the ID of another", "username", name, "from", holder.ID)
		// Random, so that nobody can occupy it in advance.
		_, err = tx.UpsertIdentity(ctx, holder.ID, "displaced-"+uuid.NewString(), holder.DisplayName, holder.Type)
		return err
	})
}

// Agent returns the stored identity of the agent whose client certificate names
// it, creating it if needed. It never returns a person's identity that merely
// has the same username.
func Agent(ctx context.Context, store domain.Store, name, displayName string) (*domain.Identity, error) {
	ident, err := find(ctx, store.GetIdentityByID, name)
	if err != nil {
		return nil, err
	}
	if ident != nil {
		if ident.Username != name && ident.Type != domain.IdentityTypeAgent {
			log.FromContext(ctx).Warn("refused a client certificate that names the ID of a person or service", "name", name, "username", ident.Username)
			return nil, nameTaken(name)
		}
		return ident, nil
	}
	holder, err := find(ctx, store.GetIdentityByUsername, name)
	if err != nil {
		return nil, err
	}
	if holder != nil && holder.Type == domain.IdentityTypeAgent {
		return holder, nil // an agent that also signs in through OIDC
	}
	if err := releaseName(ctx, store, name); err != nil {
		return nil, err
	}
	return store.UpsertIdentity(ctx, name, name, displayName, domain.IdentityTypeAgent)
}

// Certificate returns the stored identity for the principal of an SSH user
// certificate, creating it if needed. Certificates are issued to people by
// username as well as to agents, and don't say which.
func Certificate(ctx context.Context, store domain.Store, name string) (*domain.Identity, domain.NameTrust, error) {
	ident, err := find(ctx, store.GetIdentityByID, name)
	if err != nil {
		return nil, domain.NameForeign, err
	}
	if ident != nil {
		trust, err := Trust(ctx, store, ident)
		return ident, trust, err
	}
	ident, err = find(ctx, store.GetIdentityByUsername, name)
	if err == nil && ident == nil {
		ident, err = store.UpsertIdentity(ctx, name, name, name, domain.IdentityTypeUser)
	}
	return ident, domain.NameVouched, err
}

// Person returns the person with the OIDC subject id as if they were signed in, but
// without the groups of their token. It stores nothing.
func Person(ctx context.Context, store domain.Store, id string) (domain.Caller, error) {
	who := domain.Principal{Kind: domain.PrincipalUser, ID: id}
	return Preview(ctx, store, domain.Caller{Subject: id, Principal: who}, who.Kind, true)
}

// Preview completes a hypothetical caller as a real request would, without
// storing anything. human asks about an OIDC sign-in, and kind
// domain.PrincipalAgent about a client certificate. Otherwise it is about the
// keys of a stored identity, or an agent that has not connected yet.
func Preview(ctx context.Context, store domain.Store, id domain.Caller, kind string, human bool) (domain.Caller, error) {
	var holder *domain.Identity // of the username
	var err error
	if id.Username != "" {
		if holder, err = find(ctx, store.GetIdentityByUsername, id.Username); err != nil {
			return id, err
		}
	}
	switch {
	case human:
		id.AuthMethod, id.Type = domain.AuthMethodOIDC, domain.IdentityTypeUser
		if id.Subject == "" && holder != nil && holder.ID != holder.Username && holder.Type != domain.IdentityTypeAgent {
			id.Subject = holder.ID
		}
		return resolve(ctx, store, id)

	case kind == domain.PrincipalAgent:
		id.NameTrust = domain.NameVouched
		if id.Subject == "" {
			id.Subject = id.Username
		} else if id.Username == "" {
			id.Username = id.Subject
		}
		return id, nil
	}

	stored := holder
	if id.Subject != "" {
		if stored, err = find(ctx, store.GetIdentityByID, id.Subject); err != nil {
			return id, err
		}
	}
	if stored != nil {
		id.Subject, id.Username = stored.ID, stored.Username
		id.NameTrust, err = Trust(ctx, store, stored)
		return id, err
	}
	if holder != nil {
		return id, nameTaken(id.Username)
	}
	id.NameTrust, err = Trust(ctx, store, &domain.Identity{ID: id.Subject, Username: id.Username})
	if id.NameTrust == domain.NameClaimed && kind == "" {
		id.NameTrust = domain.NameVouched
	}
	return id, err
}
