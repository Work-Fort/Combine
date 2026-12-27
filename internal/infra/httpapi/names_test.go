package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"charm.land/log/v2"
	"github.com/charmbracelet/keygen"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	git "github.com/Work-Fort/Combine/internal/infra/gitutil"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/principal"
	"github.com/Work-Fort/Combine/tests/testports"
)

const (
	kazID    = "5a0c1f0e-6b1d-4a6e-9f39-000000000001"
	bossID   = "5a0c1f0e-6b1d-4a6e-9f39-000000000002"
	evaID    = "5a0c1f0e-6b1d-4a6e-9f39-000000000003"
	absentID = "5a0c1f0e-6b1d-4a6e-9f39-000000000004"
)

const namesPolicy = `{
	"groups": {"super_admin": ["` + bossID + `", "titular"], "crew": ["` + bossID + `", "` + absentID + `", "flow", "sub-opaque", "member", "crew-*"]},
	"combine": [
		{"repo": "person", "principals": ["kazw"], "capabilities": ["repo:read"]},
		{"repo": "subjects", "principals": ["` + bossID + `", "` + absentID + `", "sub-opaque"], "capabilities": ["repo:read"]},
		{"repo": "crew", "principals": ["group:crew"], "capabilities": ["repo:read"]},
		{"repo": "agents", "principals": ["flow", "late"], "capabilities": ["repo:read"]},
		{"repo": "workers", "principals": ["local-worker-*"], "capabilities": ["repo:read"]}
	]
}`

// names authenticates callers the way the listeners do.
type names struct {
	*testing.T
	st  domain.Store
	ctx context.Context
	v   *stubValidator
	web *HTTPAuth
	tls *HTTPAuth
}

func newNames(t *testing.T, st domain.Store) *names {
	t.Helper()
	pol, err := policy.Parse([]byte(namesPolicy))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(t.Context(), st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithStoreContext(t.Context(), st)
	ctx = policy.WithProviderContext(ctx, policy.NewProvider(st, nil, policy.Bootstrap{Admins: []string{"root", absentID}}))
	v := &stubValidator{}
	return &names{
		T: t, st: st, ctx: ctx, v: v,
		web: NewHTTPAuth(HTTPAuthOptions{OIDCValidator: v, Store: st}),
		tls: NewHTTPAuth(HTTPAuthOptions{Store: st, MTLSOnly: true}),
	}
}

// person signs in as the holder of a token with these claims.
func (n *names) person(sub, username string) (auth.Identity, error) {
	n.v.id = auth.Identity{Subject: sub, Username: username, AuthMethod: "oidc", Type: "user", Principal: domain.Principal{Kind: "user", ID: sub}}
	_, id, err := n.web.AuthenticateBearer(n.ctx, "jwt")
	return id, err
}

func (n *names) mustPerson(sub, username string) auth.Identity {
	n.Helper()
	id, err := n.person(sub, username)
	if err != nil {
		n.Fatalf("sign in %s as %q: %v", sub, username, err)
	}
	return id
}

func (n *names) refused(sub, username string) {
	n.Helper()
	if _, err := n.person(sub, username); !errors.Is(err, principal.ErrNameTaken) {
		n.Errorf("sign in %s as %q: %v, want ErrNameTaken", sub, username, err)
	}
}

func (n *names) mtls(name string) (*domain.Identity, auth.Identity) {
	n.Helper()
	r := httptest.NewRequestWithContext(n.ctx, http.MethodGet, "/", nil)
	r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{Subject: pkix.Name{CommonName: name}}}}}
	ident, id, err := n.tls.AuthenticateRequest(r)
	if err != nil {
		n.Fatalf("mtls %s: %v", name, err)
	}
	return ident, id
}

// newKey makes a cbk_ key for a stored identity and returns a function that
// uses it.
func (n *names) newKey(identityID string) func() auth.Identity {
	n.Helper()
	plain, prefix, hash, err := auth.GenerateAPIKey()
	if err != nil {
		n.Fatal(err)
	}
	if _, err := n.st.CreateAPIKey(n.ctx, &domain.APIKey{IdentityID: identityID, Name: "k", KeyPrefix: prefix, KeyHash: hash}); err != nil {
		n.Fatal(err)
	}
	return func() auth.Identity {
		n.Helper()
		_, id, err := n.web.AuthenticateBearer(n.ctx, plain)
		if err != nil {
			n.Fatal(err)
		}
		return id
	}
}

// expect checks which of the policy's repositories id can read.
func (n *names) expect(who string, id auth.Identity, want ...string) {
	n.Helper()
	pol := policy.ActiveFromContext(n.ctx)
	var got []string
	for _, repo := range []string{"person", "subjects", "crew", "agents", "workers", "other"} {
		if pol.Allows(policy.CallerOf(id), "repo:read", repo, "") {
			got = append(got, repo)
		}
	}
	if !slices.Equal(got, want) {
		n.Errorf("%s reads %v, want %v", who, got, want)
	}
}

func (n *names) stored(id string) *domain.Identity {
	n.Helper()
	ident, err := n.st.GetIdentityByID(n.ctx, id)
	if err != nil {
		n.Fatal(err)
	}
	return ident
}

func (n *names) store(id, username, identityType string) {
	n.Helper()
	if _, err := n.st.UpsertIdentity(n.ctx, id, username, username, identityType); err != nil {
		n.Fatal(err)
	}
}

var everything = []string{"person", "subjects", "crew", "agents", "workers", "other"}

func TestNames_OwnUsername(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		n := newNames(t, st)
		// Access tokens may come first and don't name their holder.
		n.expect("unnamed", n.mustPerson(kazID, ""))
		n.expect("person", n.mustPerson(kazID, "kazw"), "person")
		key := n.newKey(kazID)
		n.expect("key", key(), "person")

		id := n.mustPerson(kazID, "")
		n.expect("access token", id, "person")
		if got := n.stored(kazID); id.Username != "kazw" || got.Username != "kazw" || got.DisplayName != "kazw" {
			t.Errorf("after an access token: %+v, stored %+v", id, got)
		}
		n.expect("key after an access token", key(), "person")
		n.expect("boss", n.mustPerson(bossID, "boss"), everything...)
		n.expect("boss with an access token", n.mustPerson(bossID, ""), everything...)
		n.expect("boss's key", n.newKey(bossID)(), "subjects", "crew")

		// Only subjects make super admins.
		titular := n.mustPerson(evaID, "titular")
		n.expect("listed by username", titular)
		if policy.ActiveFromContext(n.ctx).IsSuperAdmin(policy.CallerOf(titular)) {
			t.Error("a username made a super admin")
		}
	})
}

func TestNames_Rename(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		n := newNames(t, st)
		n.mustPerson(kazID, "kazw")
		key := n.newKey(kazID)

		n.expect("renamed", n.mustPerson(kazID, "kaz"))
		n.expect("renamed person's key", key())
		if got := n.stored(kazID).Username; got != "kaz" {
			t.Errorf("stored username = %q", got)
		}

		// Nobody takes a name from the policy by changing theirs, not even in
		// two steps.
		for _, name := range []string{"late", "member", "local-worker-1", "crew-1", "root", "titular", kazID, "late"} {
			id := n.mustPerson(kazID, name)
			n.expect("renamed to "+name, id)
			n.expect("key after "+name, key())
			if id.Username != "kaz" || n.stored(kazID).Username != "kaz" {
				t.Errorf("renamed to %s: %q, stored %q", name, id.Username, n.stored(kazID).Username)
			}
		}

		// A rule written for a name that the person has works.
		snap := policy.ProviderFromContext(n.ctx).Snapshot(n.ctx)
		next := snap.Policy.Clone()
		next.Combine[0].Principals = []string{"kaz"}
		if _, err := policy.Save(n.ctx, st, next, snap.Revision, "t", ""); err != nil {
			t.Fatal(err)
		}
		policy.ProviderFromContext(n.ctx).Invalidate()
		n.expect("new rule", n.mustPerson(kazID, "kaz"), "person")
		n.expect("new rule by key", key(), "person")
	})
}

func TestNames_OfOthers(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		n := newNames(t, st)
		n.mustPerson(kazID, "kazw")
		n.mustPerson(bossID, "boss")
		n.mustPerson("sub-opaque", "opal")
		n.mtls("flow")

		// New and known people alike.
		for range 2 {
			for _, name := range []string{"kazw", bossID, "sub-opaque", "opal", "flow"} {
				n.refused(evaID, name)
			}
			n.expect("eva", n.mustPerson(evaID, "eva"))
		}

		// Rows from before such names were refused.
		for _, name := range []string{bossID, "sub-opaque", absentID} {
			n.store(evaID, name, "user")
			n.expect("key of "+name, n.newKey(evaID)())
			n.expect("access token of "+name, n.mustPerson(evaID, ""))
		}

		// Never signed in, but the name has the form of a subject.
		n.store(evaID, evaID, "user")
		n.expect("named like an absent subject", n.mustPerson(evaID, absentID))
		// Its owner is not locked out, and nobody else keeps it.
		n.expect("absent person", n.mustPerson(absentID, ""), everything...)
		if got := n.stored(evaID).Username; got == absentID {
			t.Error("a username still equals someone's subject")
		}
		n.refused(evaID, absentID)
	})
}

func TestNames_Wildcards(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		n := newNames(t, st)
		// A first sign-in may use any free name, but it matches no wildcard.
		n.expect("worker name", n.mustPerson(evaID, "local-worker-1"))
		n.expect("worker name by key", n.newKey(evaID)())
		n.expect("group member name", n.mustPerson(kazID, "crew-1"))

		_, worker := n.mtls("local-worker-2")
		n.expect("worker", worker, "workers")
		n.expect("worker's key", n.newKey("local-worker-2")(), "workers")
		n.store("local-worker-3", "local-worker-3", "user") // as SSH certificates do
		n.expect("key of a worker with an SSH certificate", n.newKey("local-worker-3")(), "workers")
		_, crew := n.mtls("crew-2")
		n.expect("crew", crew, "crew")

		// An agent whose issuer names it.
		n.v.id = auth.Identity{Subject: "a-1", Username: "local-worker-4", AuthMethod: "oidc", Type: "agent", NameTrust: auth.NameVouched}
		ident, id, err := n.web.AuthenticateBearer(n.ctx, "jwt")
		if err != nil {
			t.Fatal(err)
		}
		n.expect("OIDC agent", id, "workers")
		n.expect("OIDC agent's key", n.newKey(ident.ID)(), "workers")
		if same, _ := n.mtls("local-worker-4"); same.ID != ident.ID {
			t.Errorf("client certificate of an OIDC agent got %+v", same)
		}
	})
}

func TestNames_AgentConnectsLater(t *testing.T) {
	for _, stored := range []string{"user", "service"} {
		eachStore(t, func(t *testing.T, st domain.Store) {
			n := newNames(t, st)
			n.mustPerson(evaID, "late")
			n.store(evaID, "late", stored)
			key := n.newKey(evaID)

			ident, id := n.mtls("late")
			if ident.ID != "late" || ident.Username != "late" || ident.Type != "agent" {
				t.Fatalf("agent got %+v", ident)
			}
			n.expect("agent", id, "agents")
			n.expect("agent's key", n.newKey("late")(), "agents")
			n.expect("person's key", key())
			n.expect("person's access token", n.mustPerson(evaID, ""))
			n.refused(evaID, "late")
			n.expect("person with another name", n.mustPerson(evaID, "eva"))
			if again, _ := n.mtls("late"); again.ID != "late" {
				t.Errorf("agent got %+v", again)
			}
		})
	}
}

func TestNames_StoredAsService(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		n := newNames(t, st)
		n.store(bossID, "boss", "service")
		if err := policy.CheckSuperAdmins(n.ctx, st, mustPolicy(t, `{"groups":{"super_admin":["x"]}}`),
			mustPolicy(t, `{"groups":{"super_admin":["`+bossID+`"]}}`), policy.Caller{Subject: "x", Human: true}); err != nil {
			t.Errorf("stored service row: %v", err)
		}
		n.expect("boss", n.mustPerson(bossID, "boss"), everything...)
		if got := n.stored(bossID).Type; got != "user" {
			t.Errorf("stored type = %s", got)
		}
	})
}

func mustPolicy(t *testing.T, doc string) *policy.Policy {
	t.Helper()
	p, err := policy.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// check-live must agree with the request it describes.
func TestNames_CheckLive(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		n := newNames(t, st)
		n.mustPerson(kazID, "kazw")
		n.mustPerson(bossID, "boss")
		n.mustPerson(evaID, "local-worker-1")
		n.mtls("flow")
		n.mtls("local-worker-2")

		call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.Default())
		for name, c := range map[string]struct {
			body  string
			repo  string
			allow bool
			super bool
			note  bool
		}{
			"person":                {`"username":"kazw","human":true`, "person", true, false, false},
			"person, full":          {`"username":"kazw","subject":"` + kazID + `","human":true`, "person", true, false, false},
			"person by subject":     {`"subject":"` + kazID + `","human":true`, "person", true, false, false},
			"person's key":          {`"username":"kazw"`, "person", true, false, false},
			"new person":            {`"subject":"s","username":"member","human":true`, "crew", true, false, false},
			"borrowed username":     {`"subject":"s","username":"kazw","human":true`, "person", false, false, true},
			"borrowed subject":      {`"subject":"s","username":"` + bossID + `","human":true`, "subjects", false, false, true},
			"borrowed agent":        {`"subject":"s","username":"flow","human":true`, "agents", false, false, true},
			"renamed to a rule":     {`"subject":"` + kazID + `","username":"late","human":true`, "agents", false, false, false},
			"super admin":           {`"username":"boss","human":true`, "other", true, true, false},
			"super admin's key":     {`"username":"boss"`, "other", false, false, false},
			"titular":               {`"username":"titular","human":true`, "other", false, false, false},
			"person, wildcard":      {`"username":"local-worker-1","human":true`, "workers", false, false, false},
			"person's key wildcard": {`"username":"local-worker-1"`, "workers", false, false, false},
			"worker":                {`"username":"local-worker-2"`, "workers", true, false, false},
			"worker, certificate":   {`"subject":"local-worker-2","kind":"agent"`, "workers", true, false, false},
			"new worker":            {`"username":"local-worker-9"`, "workers", true, false, false},
			"agent":                 {`"username":"flow","kind":"agent"`, "agents", true, false, false},
		} {
			code, resp := call("root", "POST", "/policy/check", `{`+c.body+`,"capability":"repo:read","repo":"`+c.repo+`"}`)
			var got struct {
				Allowed bool   `json:"allowed"`
				Super   bool   `json:"super_admin"`
				Note    string `json:"note"`
			}
			if err := json.Unmarshal([]byte(resp), &got); err != nil || code != 200 {
				t.Fatalf("%s: %d %s", name, code, resp)
			}
			if got.Allowed != c.allow || got.Super != c.super || (got.Note != "") != c.note {
				t.Errorf("%s: %s", name, resp)
			}
		}
		if n.stored(kazID).Username != "kazw" {
			t.Error("a check changed the store")
		}
	})
}

func TestNames_HTTPResponses(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		n := newNames(t, st)
		n.mustPerson(kazID, "kazw")
		n.v.id = auth.Identity{Subject: evaID, Username: "kazw", AuthMethod: "oidc", Type: "user"}

		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(n.ctx, http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "Bearer jwt")
		n.web.Middleware(http.NotFoundHandler()).ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "belongs to another identity") {
			t.Errorf("got %d %s", w.Code, w.Body)
		}
	})
}

// Saving a policy reports super admins that are named by username.
func TestPolicyAPI_SuperAdminWarnings(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}, SuperAdmins: []string{"ops"}}, log.Default())
		for _, user := range []string{"ops", "root"} {
			if code, body := call(user, "GET", "/user", ""); code != 200 {
				t.Fatalf("%d %s", code, body)
			}
		}
		if code, body := call("root", "PUT", "/policy", `{}`); code != 200 || !strings.Contains(body, "--bootstrap-super-admin lists") || !strings.Contains(body, `sub-ops`) {
			t.Errorf("PUT /policy = %d %s", code, body)
		}
	})
}

// LFS tokens stand for the SSH credential that requested them.
func TestNames_LFSToken(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		n := newNames(t, st)
		cfg := config.DefaultConfig()
		cfg.DataPath = t.TempDir()
		cfg.SSH.KeyPath = cfg.DataPath + "/host_key"
		if _, err := keygen.New(cfg.SSH.KeyPath, keygen.WithKeyType(keygen.Ed25519), keygen.WithWrite()); err != nil {
			t.Fatal(err)
		}
		repo := &domain.Repo{Name: "person"}
		ctx := config.WithContext(n.ctx, cfg)
		ctx = backend.WithContext(ctx, backend.New(ctx, st, backend.BackendConfig{DataDir: cfg.DataPath, Ports: testports.New(cfg.DataPath)}, log.Default()))
		ctx = domain.WithRepoContext(ctx, repo)
		token := func(ident *domain.Identity, trust auth.NameTrust) auth.Identity {
			t.Helper()
			var out bytes.Buffer
			c := auth.ContextWithIdentity(domain.WithIdentityContext(ctx, ident), auth.Identity{Subject: ident.ID, NameTrust: trust})
			if err := git.LFSAuthenticate(c, git.ServiceCommand{Args: []string{"person", "download"}, Stdout: &out}); err != nil {
				t.Fatal(err)
			}
			var resp struct {
				Header map[string]string `json:"header"`
			}
			if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
			r.Header.Set("Authorization", resp.Header["Authorization"])
			_, id, err := authenticate(r)
			if err != nil || id.AuthMethod != "lfs-jwt" {
				t.Fatalf("%+v, %v", id, err)
			}
			return id
		}

		n.mustPerson(kazID, "kazw")
		n.mustPerson(bossID, "boss")
		n.expect("person", token(n.stored(kazID), auth.NameClaimed), "person")
		n.store(evaID, bossID, "user")
		n.expect("borrowed subject", token(n.stored(evaID), auth.NameClaimed))
		n.store(evaID, "local-worker-1", "user")
		n.expect("worker name", token(n.stored(evaID), auth.NameClaimed))
		n.expect("worker name in a certificate", token(n.stored(evaID), auth.NameVouched), "workers")
		n.mtls("local-worker-2")
		n.expect("worker", token(n.stored("local-worker-2"), auth.NameVouched), "workers")
	})
}
