package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/localseed"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/principal"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/seedfile"
	"github.com/Work-Fort/Combine/internal/pure/sshkey"
)

// setUpLocalMode imports the seed on the first start, then fills in the sign-in
// values in cfg that were not given explicitly.
func setUpLocalMode(ctx context.Context, cfg *config.Config, store domain.Store, logger *log.Logger) error {
	path := cfg.SeedFile
	if path == "" {
		path = localseed.DefaultPath
	}
	if err := localseed.Apply(ctx, store, seedfile.File(path), logger); err != nil {
		return err
	}
	saved, err := domain.LoadLocalOIDC(ctx, store)
	if err != nil {
		return err
	}
	oidc := &cfg.OIDC
	if oidc.Issuer == "" {
		oidc.Issuer = saved.Issuer
	}
	if oidc.JWKSURL == "" {
		oidc.JWKSURL = saved.JWKSURL
	}
	if oidc.ClientID == "" && len(oidc.Audiences) == 0 && saved.Audience != "" {
		oidc.Audiences = []string{saved.Audience}
	}
	if oidc.Issuer == "" || oidc.JWKSURL == "" || (oidc.ClientID == "" && len(oidc.Audiences) == 0) {
		return errors.New("an OIDC issuer, key URL and audience are required, from --oidc-issuer, --oidc-jwks-url and --oidc-audiences or the seed")
	}
	return nil
}

// localAppOwner returns the OIDC subject of the person who may open every app:
// the owner of a local server without a Hive, which has no teams. It is empty
// anywhere else, where only teams count and a missing Hive opens nothing.
func localAppOwner(ctx context.Context, cfg *config.Config, store domain.PolicyStore, logger *log.Logger) (string, error) {
	if !cfg.LocalMode || cfg.Hive.URL != "" {
		return "", nil
	}
	owner, err := localseed.Owner(ctx, store)
	if err == nil && owner == "" {
		logger.Warn("nobody can open apps: the policy did not come from a seed file, and --hive-url is not set")
	}
	return owner, err
}

// warnStaticSettings warns about startup values of settings that live in the
// database.
func warnStaticSettings(ctx context.Context, cfg *config.Config, s *settings.Service, logger *log.Logger) error {
	for _, key := range slices.Sorted(maps.Keys(cfg.StaticSettings)) {
		static := cfg.StaticSettings[key]
		if static.Source == domain.SettingFromDefault {
			continue
		}
		set, err := s.Get(ctx, key)
		if err != nil {
			return err
		}
		if set.Source == domain.SettingFromDatabase {
			logger.Warn(static.Name+" is deprecated and ignored: the database holds a value", "setting", key, "value", set.Value)
			continue
		}
		logger.Warn(static.Name+" is deprecated: save it in the database with `combine settings set`", "setting", key, "value", static.Value)
	}
	return nil
}

// seedAdminKeyIdentities upserts a synthetic admin identity for each public key
// listed in the config's initial_admin_keys. This allows LFSAuthenticate to
// resolve a real identity for JWT generation even when the key has never been
// registered through OIDC or the API.
//
// An identity made here for a key that is no longer listed loses its admin
// mark, but keeps its key.
func seedAdminKeyIdentities(ctx context.Context, cfg *config.Config, store domain.Store, logger *log.Logger) error {
	listed := make(map[string]bool)
	for _, pk := range cfg.AdminKeys() {
		fp, err := sshkey.Fingerprint(pk)
		if err != nil {
			return fmt.Errorf("fingerprint of an admin key: %w", err)
		}
		// Strip "SHA256:" prefix to get a valid identifier segment
		id := strings.TrimPrefix(fp, "SHA256:")
		listed[id] = true
		username := adminKeyUsername(id)
		displayName := "Admin Key (" + id[:12] + ")"

		identity, err := store.UpsertIdentity(ctx, id, username, displayName, "user")
		if err != nil {
			return fmt.Errorf("upsert admin key identity %s: %w", id[:12], err)
		}
		if err := store.SetIdentityAdmin(ctx, identity.ID, true); err != nil {
			return fmt.Errorf("set admin flag for %s: %w", id[:12], err)
		}
		if err := store.AddIdentityPublicKey(ctx, identity.ID, pk, domain.Principal{}); err != nil &&
			!errors.Is(err, domain.ErrAlreadyExists) {
			return fmt.Errorf("register admin key %s: %w", id[:12], err)
		}
	}

	identities, err := store.ListIdentities(ctx)
	if err != nil {
		return fmt.Errorf("list identities: %w", err)
	}
	for _, identity := range identities {
		if !identity.IsAdmin || listed[identity.ID] || !isAdminKeyIdentity(identity) {
			continue
		}
		if err := store.SetIdentityAdmin(ctx, identity.ID, false); err != nil {
			return fmt.Errorf("clear admin flag for %s: %w", identity.Username, err)
		}
		logger.Info("removed the admin mark: the key is no longer in initial_admin_keys", "username", identity.Username)
	}
	return nil
}

// adminKeyUsername returns the username of the identity made for an admin key.
// id is the key's SHA256 fingerprint without the "SHA256:" prefix.
func adminKeyUsername(id string) string {
	return "admin-key-" + id[:12]
}

// isAdminKeyIdentity reports whether seedAdminKeyIdentities made the identity:
// its ID is a whole key fingerprint and its username comes from that ID.
func isAdminKeyIdentity(identity *domain.Identity) bool {
	sum, err := base64.RawStdEncoding.DecodeString(identity.ID)
	return err == nil && len(sum) == sha256.Size && identity.Username == adminKeyUsername(identity.ID)
}

const updateHookExample = `#!/bin/sh
#
# An example hook script to echo information about the push
# and send it to the client.
#
# To enable this hook, rename this file to "update" and make it executable.

refname="$1"
oldrev="$2"
newrev="$3"

# Safety check
if [ -z "$GIT_DIR" ]; then
        echo "Don't run this script from the command line." >&2
        echo " (if you want, you could supply GIT_DIR then run" >&2
        echo "  $0 <ref> <oldrev> <newrev>)" >&2
        exit 1
fi

if [ -z "$refname" -o -z "$oldrev" -o -z "$newrev" ]; then
        echo "usage: $0 <ref> <oldrev> <newrev>" >&2
        exit 1
fi

# Check types
# if $newrev is 0000...0000, it's a commit to delete a ref.
zero=$(git hash-object --stdin </dev/null | tr '[0-9a-f]' '0')
if [ "$newrev" = "$zero" ]; then
        newrev_type=delete
else
        newrev_type=$(git cat-file -t $newrev)
fi

echo "Hi from Combine update hook!"
echo
echo "Repository: $COMBINE_REPO_NAME"
echo "RefName: $refname"
echo "Change Type: $newrev_type"
echo "Old SHA1: $oldrev"
echo "New SHA1: $newrev"

exit 0
`

// peopleLookup connects the rules to the identities in store.
func peopleLookup(store domain.Store) policy.Lookup {
	return policy.Lookup{
		People: func(ctx context.Context, p *policy.Policy, t *policy.Teams) (*policy.People, error) {
			return principal.People(ctx, store, p, t)
		},
		Person: func(ctx context.Context, id string) (domain.Caller, error) {
			return principal.Person(ctx, store, id)
		},
		In: peopleLookup,
	}
}
