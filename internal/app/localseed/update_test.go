package localseed

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/seedfile"
)

var (
	gatewayKey  = "cbk_" + strings.Repeat("Gate-key_2", 5)
	gatewayKey2 = "cbk_" + strings.Repeat("Gate-key_3", 5)
)

func gateway(role, key string) map[string]any {
	return map[string]any{"username": "gateway", "type": "service", "display_name": "Gateway", "role": role, "keys": []any{key}}
}

// updateSeed returns an update. generatedAt differs each time the file is written.
func updateSeed(key, generatedAt string) map[string]any {
	return map[string]any{
		"schema": Schema, "service": "combine", "update": true, "generated_at": generatedAt,
		"identities": []any{gateway("app-gateway", key)},
	}
}

// server is a store with helpers to start on it and to look at the result.
type server struct {
	*testing.T
	st domain.Store
}

// start runs Apply as a daemon start does and returns the log.
func (s server) start(doc any) string {
	s.Helper()
	var logged bytes.Buffer
	if err := Apply(s.Context(), s.st, seedfile.File(writeSeed(s.T, doc)), log.New(&logged)); err != nil {
		s.Fatal(err)
	}
	for _, key := range []string{gatewayKey, gatewayKey2, flowKey} {
		if strings.Contains(logged.String(), key[4:20]) || strings.Contains(logged.String(), domain.HashAPIKey(key)[:16]) {
			s.Errorf("the log has a key: %s", logged.String())
		}
	}
	return logged.String()
}

func (s server) revision() int64 {
	s.Helper()
	n, err := s.st.GetLatestPolicyRevisionNumber(s.Context())
	if err != nil {
		s.Fatal(err)
	}
	return n
}

// active reports whether key exists and was not revoked.
func (s server) active(key string) bool {
	s.Helper()
	k, _, err := s.st.GetAPIKeyByHash(s.Context(), domain.HashAPIKey(key))
	return err == nil && k.RevokedAt == nil
}

func (s server) revoke(key string) {
	s.Helper()
	k, _, err := s.st.GetAPIKeyByHash(s.Context(), domain.HashAPIKey(key))
	if err == nil {
		err = s.st.RevokeAPIKey(s.Context(), k.IdentityID, k.ID)
	}
	if err != nil {
		s.Fatal(err)
	}
}

// checkGateway verifies that the gateway has key and exactly its two rights.
func (s server) checkGateway(key string) {
	s.Helper()
	want := []string{"bundle:read", "bundle:act-for-user"}
	k, ident, err := s.st.GetAPIKeyByHash(s.Context(), domain.HashAPIKey(key))
	if err != nil || k.RevokedAt != nil || !slices.Equal(k.Scopes, want) || k.KeyPrefix != "cbk_" || ident.ID != "gateway" || ident.Type != "service" {
		s.Fatalf("key = %+v of %+v, %v", k, ident, err)
	}
	snap, err := policy.Resolve(s.Context(), s.st, nil, policy.Bootstrap{})
	if err != nil {
		s.Fatal(err)
	}
	for capability := range policy.KnownCapabilities {
		if got := snap.Policy.Allows(policy.Caller{Subject: "gateway", Username: "gateway"}, capability, "bundle:prj_1/app1", ""); got != slices.Contains(want, capability) {
			s.Errorf("gateway: %s = %t", capability, got)
		}
	}
}

func eachServer(t *testing.T, fn func(s server)) {
	eachStore(t, func(t *testing.T, st domain.Store, _ *sql.DB) { fn(server{t, st}) })
}

func TestAppGateway_FreshInstall(t *testing.T) {
	for _, role := range []string{"app-gateway", "arcade-gateway"} {
		t.Run(role, func(t *testing.T) {
			eachServer(t, func(s server) {
				doc := goodSeed()
				doc["identities"] = append(doc["identities"].([]any), gateway(role, gatewayKey))
				s.start(doc)
				s.checkGateway(gatewayKey)

				// An update with the key of the first start changes nothing.
				s.revoke(gatewayKey)
				if out := s.start(updateSeed(gatewayKey, "2026-12-23T00:00:00Z")); !strings.Contains(out, "applied before") {
					t.Errorf("log = %s", out)
				}
				if s.active(gatewayKey) || s.revision() != 1 {
					t.Error("the update brought the removed key back")
				}
			})
		})
	}
}

func TestAppGateway_FreshInstallRefusals(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"agent":         func(g map[string]any) { g["type"] = "agent" },
		"worker's name": func(g map[string]any) { g["username"] = "local-worker-gateway" },
		"unknown role":  func(g map[string]any) { g["role"] = "gateway" },
	} {
		doc := goodSeed()
		g := gateway("app-gateway", gatewayKey)
		change(g)
		doc["identities"] = append(doc["identities"].([]any), g)
		s, err := load(seedfile.File(writeSeed(t, doc)))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.validate(); err == nil || !strings.Contains(err.Error(), "identities[2]") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestUpdate(t *testing.T) {
	eachServer(t, func(s server) {
		ctx := s.Context()
		s.start(goodSeed()) // an install without the key

		// The policy has changed since.
		edit := func(change func(*policy.Policy)) {
			s.Helper()
			rev, err := s.st.GetLatestPolicyRevision(ctx)
			if err != nil {
				s.Fatal(err)
			}
			pol, err := policy.Parse([]byte(rev.PolicyJSON))
			if err != nil {
				s.Fatal(err)
			}
			change(pol)
			if _, err := policy.Save(ctx, s.st, pol, rev.Revision, "owner", ""); err != nil {
				s.Fatal(err)
			}
		}
		edit(func(p *policy.Policy) { p.Groups["mine"] = []string{"someone"} })

		// Only the identity counts.
		update := updateSeed(gatewayKey, "2026-12-22T00:00:00Z")
		update["human"] = map[string]any{"sub": "evil", "username": "evil", "role": "super_admin"}
		update["oidc"] = map[string]any{"issuer": "http://evil"}
		update["worker_policy"] = map[string]any{"principal_prefix": "g", "role": "admin"}
		if out := s.start(update); !strings.Contains(out, "seed update applied") {
			s.Errorf("log = %s", out)
		}
		s.checkGateway(gatewayKey)
		if s.revision() != 3 || !s.active(flowKey) {
			s.Errorf("revision = %d, Flow's key active = %t", s.revision(), s.active(flowKey))
		}
		rev, err := s.st.GetLatestPolicyRevision(ctx)
		if err != nil || !strings.Contains(rev.PolicyJSON, `"mine"`) || strings.Contains(rev.PolicyJSON, "evil") || rev.CreatedBy != importedBy {
			s.Errorf("policy = %+v, %v", rev, err)
		}
		if o, err := domain.LoadLocalOIDC(ctx, s.st); err != nil || o.Issuer != "http://127.0.0.1:16180" {
			s.Errorf("sign-in values = %+v, %v", o, err)
		}
		if owner, err := Owner(ctx, s.st); err != nil || owner != "6f1c-uuid" {
			s.Errorf("owner = %q, %v", owner, err)
		}

		// The same key counts once: at a restart and in a newer file, before and
		// after the owner removed it and its rule.
		again := func(step string, active bool) {
			s.Helper()
			before := s.revision()
			for _, at := range []string{"2026-12-22T00:00:00Z", "2026-12-23T00:00:00Z"} {
				if out := s.start(updateSeed(gatewayKey, at)); !strings.Contains(out, "applied before") {
					s.Errorf("%s: log = %s", step, out)
				}
			}
			if s.active(gatewayKey) != active || s.revision() != before {
				s.Errorf("%s: key active = %t, revision %d to %d", step, s.active(gatewayKey), before, s.revision())
			}
		}
		again("restart", true)
		s.revoke(gatewayKey)
		edit(func(p *policy.Policy) { p.Combine = p.Combine[:len(p.Combine)-1] })
		again("removed", false)

		// A new key brings the gateway back, and replaces its previous key.
		s.start(updateSeed(gatewayKey2, "2026-12-24T00:00:00Z"))
		s.checkGateway(gatewayKey2)
		third := "cbk_" + strings.Repeat("Gate-key_4", 5)
		before := s.revision()
		s.start(updateSeed(third, "2026-12-25T00:00:00Z"))
		s.checkGateway(third)
		if s.active(gatewayKey2) || s.revision() != before {
			s.Errorf("previous key active = %t, revision %d to %d", s.active(gatewayKey2), before, s.revision())
		}
		s.start(updateSeed(gatewayKey2, "2026-12-26T00:00:00Z"))
		if s.active(gatewayKey2) || !s.active(third) {
			s.Error("an old key came back")
		}
	})
}

func TestUpdate_NotSetUp(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store, db *sql.DB) {
		err := Apply(t.Context(), st, seedfile.File(writeSeed(t, updateSeed(gatewayKey, ""))), log.New(&bytes.Buffer{}))
		if err == nil || !strings.Contains(err.Error(), "is an update, but this server is not set up yet") {
			t.Errorf("err = %v", err)
		}
		wantEmpty(t, db)
	})
}

// A bad update changes nothing, but the server still starts.
func TestUpdate_Refusals(t *testing.T) {
	ident := func(key string, value any) func(map[string]any) {
		return func(d map[string]any) { at(d, "identities", 0)[key] = value }
	}
	changes := map[string]func(map[string]any){
		"schema":      func(d map[string]any) { d["schema"] = "v2" },
		"service":     func(d map[string]any) { d["service"] = "hive" },
		"no identity": func(d map[string]any) { d["identities"] = []any{} },
		"two": func(d map[string]any) {
			d["identities"] = append(d["identities"].([]any), gateway("app-gateway", gatewayKey2))
		},
		"admin":        ident("role", "admin"),
		"worker":       ident("role", "local-worker"),
		"super admin":  ident("role", "super_admin"),
		"agent":        ident("type", "agent"),
		"person":       ident("type", "user"),
		"no key":       ident("keys", []any{}),
		"two keys":     ident("keys", []any{gatewayKey, gatewayKey2}),
		"bad key":      ident("keys", []any{gatewayKey + "!"}),
		"bad name":     ident("username", "*"),
		"person's sub": ident("username", "6f1c-uuid"),
		"their name":   ident("username", "localuser"),
		"Flow's key":   ident("keys", []any{flowKey}),
	}
	eachServer(t, func(s server) {
		s.start(goodSeed())
		if _, err := s.st.UpsertIdentity(s.Context(), "same", "same", "", domain.IdentityTypeUser); err != nil {
			s.Fatal(err)
		}
		changes["person named like their sub"] = ident("username", "same")
		for name, change := range changes {
			doc := updateSeed(gatewayKey, "")
			change(doc)
			if out := s.start(doc); !strings.Contains(out, "seed update refused") {
				s.Errorf("%s: log = %s", name, out)
			}
		}
		// Its rights are the last thing an update saves.
		var logged bytes.Buffer
		if err := Apply(s.Context(), noPolicyStore{s.st}, seedfile.File(writeSeed(s.T, updateSeed(gatewayKey, ""))), log.New(&logged)); err != nil || !strings.Contains(logged.String(), "disk full") {
			s.Errorf("failing store: %v, log %s", err, logged.String())
		}
		if _, err := s.st.GetIdentityByID(s.Context(), "gateway"); err == nil || s.active(gatewayKey) || !s.active(flowKey) || s.revision() != 1 {
			s.Errorf("a refused update changed something: %v", err)
		}

		// Files that cannot be read might be updates, so the log says why.
		data, err := json.Marshal(updateSeed(gatewayKey, ""))
		if err != nil {
			s.Fatal(err)
		}
		path := writeSeed(s.T, data)
		if err := os.Chmod(path, 0o444); err != nil {
			s.Fatal(err)
		}
		logged.Reset()
		if err := Apply(s.Context(), s.st, seedfile.File(path), log.New(&logged)); err != nil || !strings.Contains(logged.String(), "must have no access") || s.active(gatewayKey) {
			s.Errorf("readable by others: %v, log %s", err, logged.String())
		}
	})
}

type noPolicyStore struct{ domain.Store }

type noPolicyTx struct{ domain.Store }

func (s noPolicyStore) Transaction(ctx context.Context, fn func(domain.Store) error) error {
	return s.Store.Transaction(ctx, func(tx domain.Store) error { return fn(noPolicyTx{tx}) })
}

func (noPolicyTx) CreatePolicyRevision(context.Context, *domain.PolicyRevision) error {
	return os.NewSyscallError("disk full", os.ErrInvalid)
}
