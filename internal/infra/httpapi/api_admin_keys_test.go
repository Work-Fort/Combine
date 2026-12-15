package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// eachStore runs fn on SQLite and, if COMBINE_TEST_POSTGRES_DSN names a
// disposable database, on Postgres.
func eachStore(t *testing.T, fn func(t *testing.T, st domain.Store)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { fn(t, openTestStore(t)) })
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
		}
		st, err := infra.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, table := range []string{"identities", "policy_revisions"} {
			if _, err := db.ExecContext(t.Context(), "DELETE FROM "+table); err != nil {
				t.Fatal(err)
			}
		}
		fn(t, st)
	})
}

// flowMintedKey and flowListedKey are the types that Flow's HTTPKeyMinter
// decodes responses into.
type (
	flowMintedKey struct {
		Key string `json:"key"`
	}
	flowListedKey struct {
		ID        string `json:"id"`
		Principal string `json:"principal"`
		RevokedAt string `json:"revoked_at"`
	}
)

const adminKeysPolicy = `{
	"groups": {"super_admin": ["boss"]},
	"combine": [
		{"repo": "*", "principals": ["kazw"], "capabilities": ["policy:admin"]},
		{"repo": "*", "principals": ["minter"], "capabilities": ["policy:admin", "repo:read"]},
		{"repo": "*", "principals": ["ops"], "capabilities": ["policy:read", "policy:onboard", "key:manage"]},
		{"repo": "*", "principals": ["local-worker-*"], "capabilities": ["repo:read", "repo:admin", "key:manage"]}
	]
}`

type keyAPI struct {
	t    *testing.T
	st   domain.Store
	call func(user, method, path, body string) (int, string)
	log  *bytes.Buffer
}

// newKeyAPI starts with adminKeysPolicy active. "boot" and "super" are the
// bootstrap admin and super admin.
func newKeyAPI(t *testing.T, st domain.Store) *keyAPI {
	t.Helper()
	k := &keyAPI{t: t, st: st, log: &bytes.Buffer{}}
	logger := log.NewWithOptions(k.log, log.Options{Level: log.DebugLevel})
	k.call = newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root", "boot"}, SuperAdmins: []string{"super"}}, logger)
	pol, err := policy.Parse([]byte(adminKeysPolicy))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(t.Context(), st, pol, 0, "test", ""); err != nil {
		t.Fatal(err)
	}
	return k
}

func (k *keyAPI) expect(want int, user, method, path, body string) string {
	k.t.Helper()
	got, resp := k.call(user, method, path, body)
	if got != want {
		k.t.Errorf("%s %s %s %s = %d, want %d: %s", user, method, path, body, got, want, resp)
	}
	return resp
}

func (k *keyAPI) create(user, principal, scopes, extra string) (id, key string) {
	k.t.Helper()
	resp := k.expect(201, user, "POST", "/api-keys", fmt.Sprintf(`{"name":"n","principal":%q,"scopes":[%s]%s}`, principal, scopes, extra))
	var out struct {
		ID string `json:"id"`
		flowMintedKey
	}
	if err := json.Unmarshal([]byte(resp), &out); err != nil || out.ID == "" || !auth.IsAPIKey(out.Key) {
		k.t.Fatalf("create = %s (%v)", resp, err)
	}
	return out.ID, out.Key
}

func (k *keyAPI) list(user, principal string) []flowListedKey {
	k.t.Helper()
	var keys []flowListedKey
	if err := json.Unmarshal([]byte(k.expect(200, user, "GET", "/api-keys?principal="+principal, "")), &keys); err != nil {
		k.t.Fatal(err)
	}
	return keys
}

func TestAdminAPIKeys_FlowContract(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		k := newKeyAPI(t, st)
		// Flow authenticates with a key that holds only policy:admin.
		_, minter := k.create("kazw", "minter", `"policy:admin"`, "")

		id, key := k.create(minter, "local-worker-1", `"repo:read"," ","key:manage"`, "")
		if ident, err := st.GetIdentityByUsername(t.Context(), "local-worker-1"); err != nil || ident.Type != domain.IdentityTypeAgent || ident.IsAdmin {
			t.Errorf("identity = %+v, %v", ident, err)
		}
		if stored, _, err := st.GetAPIKeyByHash(t.Context(), auth.HashAPIKey(key)); err != nil || stored.Principal != (domain.Principal{}) {
			t.Errorf("stored key = %+v, %v: it must record no creator", stored, err)
		}

		keys := k.list(minter, "local-worker-1")
		if len(keys) != 1 || keys[0] != (flowListedKey{ID: id, Principal: "local-worker-1"}) {
			t.Errorf("list = %+v", keys)
		}
		raw := k.expect(200, minter, "GET", "/api-keys?principal=local-worker-1", "")
		var full []map[string]any
		if err := json.Unmarshal([]byte(raw), &full); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"id", "name", "principal", "key_prefix", "scopes", "expires_at", "created_at"} {
			if _, ok := full[0][field]; !ok {
				t.Errorf("list has no %s: %s", field, raw)
			}
		}
		if got := fmt.Sprint(full[0]["scopes"]); got != "[repo:read key:manage]" {
			t.Errorf("scopes = %s", got)
		}

		// Works within its scopes only, whatever the rules allow.
		k.expect(200, key, "GET", "/repos", "")
		k.expect(200, key, "GET", "/user/tokens", "")
		k.expect(403, key, "POST", "/repos", `{"name":"r"}`)

		other, _ := k.create(minter, "local-worker-2", `"repo:read"`, "")
		k.expect(204, minter, "DELETE", "/api-keys/"+id, "")
		k.expect(401, key, "GET", "/repos", "")
		k.expect(404, minter, "DELETE", "/api-keys/"+id, "")
		if keys := k.list(minter, "local-worker-1"); len(keys) != 1 || keys[0].RevokedAt == "" {
			t.Errorf("list after revoking = %+v", keys)
		}
		if keys := k.list(minter, "local-worker-2"); len(keys) != 1 || keys[0].ID != other || keys[0].RevokedAt != "" {
			t.Errorf("other key = %+v", keys)
		}
		for _, missing := range []string{"999999", "0", "-1", "abc", "99999999999999999999"} {
			k.expect(404, minter, "DELETE", "/api-keys/"+missing, "")
		}

		if got := k.expect(200, minter, "GET", "/api-keys?principal=nobody", ""); strings.TrimSpace(got) != "[]" {
			t.Errorf("unknown principal = %q", got)
		}
		k.expect(400, minter, "GET", "/api-keys", "")
		k.expect(400, minter, "GET", "/api-keys?principal=", "")

		// The plaintext shows up once, and every change is logged.
		logged := k.log.String()
		for _, secret := range []string{key, minter} {
			if strings.Contains(raw, secret) || strings.Contains(logged, secret) {
				t.Error("plaintext key listed or logged")
			}
		}
		for _, want := range []string{"API key created", "API key revoked"} {
			if !strings.Contains(logged, want) || !strings.Contains(logged, "by=minter") ||
				!strings.Contains(logged, "principal=local-worker-1 key_id="+id) {
				t.Errorf("log has no complete %q entry:\n%s", want, logged)
			}
		}
	})
}

func TestAdminAPIKeys_Expiry(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		k := newKeyAPI(t, st)
		at := func(d time.Duration) string {
			return `,"expires_at":"` + time.Now().Add(d).Format(time.RFC3339Nano) + `"`
		}
		_, key := k.create("kazw", "local-worker-1", `"repo:read"`, at(700*time.Millisecond))
		_, lasting := k.create("kazw", "local-worker-1", `"repo:read"`, at(time.Hour))
		k.expect(200, key, "GET", "/repos", "")
		time.Sleep(800 * time.Millisecond)
		k.expect(401, key, "GET", "/repos", "")
		k.expect(200, lasting, "GET", "/repos", "")
		k.create("kazw", "local-worker-1", `"repo:read"`, `,"expires_at":null`)
		for _, bad := range []string{at(-time.Second), `,"expires_at":"soon"`, `,"expires_at":""`, `,"expires":"2099-01-01T00:00:00Z"`} {
			k.expect(400, "kazw", "POST", "/api-keys", `{"name":"n","principal":"local-worker-1","scopes":["repo:read"]`+bad+`}`)
		}
	})
}

func TestAdminAPIKeys_Refusals(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		k := newKeyAPI(t, st)
		ctx := t.Context()
		for _, i := range [][3]string{
			{"sub-alice", "alice", domain.IdentityTypeUser},
			{"svc", "svc", domain.IdentityTypeService},
			{"opaque", "renamed", domain.IdentityTypeAgent},
			{"boot", "alias", domain.IdentityTypeAgent},
		} {
			if _, err := st.UpsertIdentity(ctx, i[0], i[1], i[1], i[2]); err != nil {
				t.Fatal(err)
			}
		}

		const good = `{"name":"n","principal":"local-worker-1","scopes":["repo:read"]}`
		id, worker := k.create("kazw", "local-worker-1", `"repo:read","key:manage"`, "")
		_, unprivileged := k.create("kazw", "minter", `"repo:read"`, "")
		// Neither key:manage nor policy:onboard is enough, nor is a key whose
		// scopes leave out its owner's policy:admin.
		for _, user := range []string{"ops", "bot", "scoped", worker, unprivileged} {
			k.expect(403, user, "POST", "/api-keys", good)
			k.expect(403, user, "GET", "/api-keys?principal=local-worker-1", "")
			k.expect(403, user, "GET", "/api-keys", "")
			k.expect(403, user, "DELETE", "/api-keys/"+id, "")
			k.expect(403, user, "DELETE", "/api-keys/none", "")
		}
		k.expect(401, "nobody", "POST", "/api-keys", good)
		// The self-service route stays limited to the caller's own keys, and
		// its IDs stay numbers.
		k.expect(404, "ops", "DELETE", "/user/tokens/"+id, "")
		if own := k.expect(200, worker, "GET", "/user/tokens", ""); !strings.Contains(own, `"id":`+id+`,`) {
			t.Errorf("/user/tokens = %s", own)
		}

		for _, bad := range []string{
			``, `[]`, `{"principal":"w","scopes":["repo:read"]}`, `{"name":" ","principal":"w","scopes":["repo:read"]}`,
			`{"name":"n","scopes":["repo:read"]}`, `{"name":"n","principal":"","scopes":["repo:read"]}`,
			`{"name":"n","principal":"w"}`, `{"name":"n","principal":"w","scopes":[]}`, `{"name":"n","principal":"w","scopes":null}`,
			`{"name":"n","principal":"w","scopes":[""," "]}`, `{"name":"n","principal":"w","scopes":["repo:fly"]}`,
			`{"name":"n","principal":"w","scopes":["repo:read","*"]}`, `{"name":"n","principal":"w","scopes":["repo:read,repo:write"]}`,
			`{"name":"n","principal":"local-*","scopes":["repo:read"]}`, `{"name":"n","principal":"team:eng","scopes":["repo:read"]}`,
			`{"name":"n","principal":"1w","scopes":["repo:read"]}`, `{"name":"n","principal":" w","scopes":["repo:read"]}`,
		} {
			k.expect(400, "kazw", "POST", "/api-keys", bad)
		}
		if _, err := st.GetIdentityByUsername(ctx, "w"); err == nil {
			t.Error("a refused request created an identity")
		}

		for name, why := range map[string]string{
			"alice":  "a person",
			"svc":    "a service",
			"kazw":   "a person who signed in",
			"boss":   "a super admin in the policy",
			"super":  "a bootstrap super admin",
			"boot":   "a bootstrap admin",
			"alias":  "an agent whose ID is a bootstrap principal",
			"opaque": "the ID of another identity",
		} {
			if code, resp := k.call("kazw", "POST", "/api-keys", fmt.Sprintf(`{"name":"n","principal":%q,"scopes":["repo:read"]}`, name)); code != 409 {
				t.Errorf("key for %s (%s) = %d: %s", name, why, code, resp)
			}
		}
		if ident, err := st.GetIdentityByID(ctx, "opaque"); err != nil || ident.Username != "renamed" {
			t.Errorf("identity taken over: %+v, %v", ident, err)
		}
		k.create("kazw", "renamed", `"repo:read"`, "") // an existing agent is fine
	})
}

func TestAdminAPIKeys_NoPolicy(t *testing.T) {
	st := openTestStore(t)
	call := newPolicyAPIOn(t, st, policy.Bootstrap{}, log.Default())
	for _, c := range [][3]string{
		{"POST", "/api-keys", `{"name":"n","principal":"w","scopes":["repo:read"]}`}, {"GET", "/api-keys?principal=w", ""}, {"DELETE", "/api-keys/1", ""},
	} {
		if code, body := call("kazw", c[0], c[1], c[2]); code != 403 {
			t.Errorf("%v = %d: %s", c, code, body)
		}
	}
}

// A policy stored before wildcards were checked loads, warns, and can be
// edited, but new malformed entries are refused.
func TestPolicyAPI_Wildcards(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		k := newKeyAPI(t, st)
		old, err := policy.Parse([]byte(`{
			"groups": {"broken": ["*", "b*t"], "super_admin": ["o*"], "plain": []},
			"combine": [
				{"repo": "*", "principals": ["ops"], "capabilities": ["policy:onboard"]},
				{"repo": "*", "principals": ["group:broken", "b*t", "team:b*", "group:brok*"], "capabilities": ["*"]}
			]}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := policy.Save(t.Context(), st, old, 1, "old", ""); err != nil {
			t.Fatal(err)
		}

		k.expect(403, "bot", "GET", "/policy", "")
		if got := k.expect(200, "ops", "GET", "/policy", ""); strings.Count(got, "matches nothing") != 6 {
			t.Errorf("warnings: %s", got)
		}
		if got := k.expect(200, "ops", "PUT", "/policy/groups/plain/members/new", ""); !strings.Contains(got, "matches nothing") {
			t.Errorf("no warning after saving: %s", got)
		}
		k.expect(200, "root", "PUT", "/policy/groups/plain/members/ci-*", "")
		for _, c := range [][3]string{
			{"PUT", "/policy/groups/plain/members/*", ""},
			{"PUT", "/policy/groups/plain/members/c*i", ""},
			{"POST", "/policy/groups", `{"name":"x","members":["team:e*"]}`},
			{"POST", "/policy/rules", `{"repo":"a","principals":["team:eng-*"],"capabilities":["repo:read"]}`},
			{"POST", "/policy/rules", `{"repo":"a","principals":["group:eng-*"],"capabilities":["repo:read"]}`},
			{"POST", "/policy/rules", `{"repo":"a","principals":["x**"],"capabilities":["repo:read"]}`},
		} {
			if got := k.expect(400, "root", c[0], c[1], c[2]); !strings.Contains(got, "invalid wildcard") {
				t.Errorf("%v: %s", c, got)
			}
		}
		k.expect(403, "ops", "PUT", "/policy/groups/plain/members/w-*", "")
		k.expect(403, "ops", "DELETE", "/policy/groups/plain/members/ci-*", "")
		k.expect(403, "ops", "POST", "/policy/rules", `{"repo":"a","principals":["w-*"],"capabilities":["repo:read"]}`)

		k.expect(201, "root", "POST", "/policy/rules", `{"repo":"app","principals":["w-*"],"capabilities":["repo:write"]}`)
		for name, want := range map[string]string{"w-1": `"allowed":true`, "w-": `"allowed":false`} {
			if got := k.expect(200, "ops", "POST", "/policy/check", `{"username":"`+name+`","capability":"repo:write","repo":"app"}`); !strings.Contains(got, want) {
				t.Errorf("check %s = %s", name, got)
			}
		}
		k.expect(200, "root", "DELETE", "/policy/groups/broken", "")
	})
}

// agent-key:manage reaches the keys of ordinary agents and nothing else.
func TestAgentKeyManage(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		ctx := t.Context()
		k := newKeyAPI(t, st)
		for _, i := range [][3]string{
			{"flow", "flow", domain.IdentityTypeService},
			{"sub-alice", "alice", domain.IdentityTypeUser},
			{"svc", "svc", domain.IdentityTypeService},
			{"id-chief", "chief", domain.IdentityTypeAgent},
		} {
			if _, err := st.UpsertIdentity(ctx, i[0], i[1], i[1], i[2]); err != nil {
				t.Fatal(err)
			}
		}
		pol, err := policy.Parse([]byte(`{
			"groups": {"super_admin": ["boss"], "leads": ["lead-*"], "minters": ["peer"]},
			"combine": [
				{"repo": "*", "principals": ["kazw"], "capabilities": ["policy:admin"]},
				{"repo": "*", "principals": ["flow", "group:minters", "bot"], "capabilities": ["agent-key:manage"]},
				{"repo": "*", "principals": ["ops"], "capabilities": ["policy:onboard", "key:manage"]},
				{"repo": "*", "principals": ["id-chief"], "capabilities": ["policy:read"]},
				{"repo": "*", "principals": ["group:leads"], "capabilities": ["policy:onboard"]},
				{"repo": "one", "principals": ["star"], "capabilities": ["*"]},
				{"repo": "*", "principals": ["local-worker-*"], "capabilities": ["repo:read", "key:manage"]}
			]}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := policy.Save(ctx, st, pol, 1, "test", ""); err != nil {
			t.Fatal(err)
		}
		seedKey := func(owner string, scopes ...string) (string, string) {
			t.Helper()
			plaintext, prefix, hash, err := auth.GenerateAPIKey()
			if err != nil {
				t.Fatal(err)
			}
			key, err := st.CreateAPIKey(ctx, &domain.APIKey{IdentityID: owner, Name: "n", KeyPrefix: prefix, KeyHash: hash, Scopes: scopes})
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprint(key.ID), plaintext
		}
		flowID, flow := seedKey("flow", policy.CapAgentKeyManage)

		// Agents: everything works.
		id, worker := k.create(flow, "local-worker-1", `"repo:read","key:manage"`, "")
		if keys := k.list(flow, "local-worker-1"); len(keys) != 1 || keys[0].ID != id {
			t.Errorf("keys = %+v", keys)
		}
		_, other := k.create("bot", "local-worker-2", `"repo:read"`, "")
		k.expect(403, other, "GET", "/api-keys?principal=local-worker-2", "")

		// Everyone else's keys look like they don't exist.
		aliceID, _ := seedKey("sub-alice", "repo:read")
		svcID, _ := seedKey("svc", "repo:read")
		for principal, keyID := range map[string]string{"alice": aliceID, "svc": svcID, "flow": flowID} {
			if keys := k.list(flow, principal); len(keys) != 0 {
				t.Errorf("flow sees the keys of %s: %+v", principal, keys)
			}
			if keys := k.list("kazw", principal); len(keys) != 1 {
				t.Errorf("policy:admin sees %d keys of %s, want 1", len(keys), principal)
			}
			got := k.expect(404, flow, "DELETE", "/api-keys/"+keyID, "")
			if want := k.expect(404, flow, "DELETE", "/api-keys/999999", ""); got != want {
				t.Errorf("revoking a key of %s = %q, want %q as for a missing one", principal, got, want)
			}
			k.expect(409, flow, "POST", "/api-keys", fmt.Sprintf(`{"name":"n","principal":%q,"scopes":["repo:read"]}`, principal))
		}

		for _, scope := range []string{"policy:read", "policy:onboard", "policy:admin", "agent-key:manage"} {
			body := fmt.Sprintf(`{"name":"n","principal":"fresh","scopes":["repo:read",%q]}`, scope)
			k.expect(403, flow, "POST", "/api-keys", body)
		}
		for _, principal := range []string{"chief", "lead-1", "peer", "star", "boss", "boot"} {
			k.expect(409, flow, "POST", "/api-keys", fmt.Sprintf(`{"name":"n","principal":%q,"scopes":["repo:read"]}`, principal))
		}
		for _, name := range []string{"fresh", "lead-1", "peer", "star"} {
			if _, err := st.GetIdentityByUsername(ctx, name); err == nil {
				t.Errorf("a refused request created %s", name)
			}
		}
		// policy:admin keeps all of that.
		k.create("kazw", "peer", `"agent-key:manage"`, "")
		k.create("kazw", "star", `"repo:read"`, "")

		// The policy and settings stay out of reach, as do the caller's own keys.
		for _, c := range [][3]string{
			{"GET", "/policy", ""},
			{"PUT", "/policy", `{}`},
			{"GET", "/policy/rules", ""},
			{"GET", "/policy/revisions", ""},
			{"POST", "/policy/rollback", `{"revision":1}`},
			{"POST", "/policy/groups", `{"name":"g"}`},
			{"POST", "/policy/rules", `{"repo":"*","principals":["flow"],"capabilities":["*"]}`},
			{"POST", "/policy/check", `{}`},
			{"GET", "/policy/audit", ""},
			{"GET", "/settings", ""},
			{"POST", "/user/tokens", `{"name":"n"}`},
			{"GET", "/user/tokens", ""},
		} {
			k.expect(403, flow, c[0], c[1], c[2])
		}
		// Neither the rule nor the scope is enough alone.
		_, narrow := seedKey("flow", "repo:read")
		_, scopeOnly := seedKey("id-chief", policy.CapAgentKeyManage)
		for _, key := range []string{narrow, scopeOnly, worker, "ops"} {
			k.expect(403, key, "GET", "/api-keys?principal=local-worker-1", "")
		}

		// policy:onboard cannot hand it out, take it away or change who has it.
		for _, c := range [][3]string{
			{"POST", "/policy/rules", `{"repo":"*","principals":["new"],"capabilities":["agent-key:manage"]}`},
			{"DELETE", "/policy/rules/1?expected_revision=2", ""},
			{"PUT", "/policy/rules/1?expected_revision=2", `{"repo":"*","principals":["flow"],"capabilities":["repo:read"]}`},
			{"PUT", "/policy/groups/minters/members/new", ""},
			{"DELETE", "/policy/groups/minters/members/peer", ""},
			{"DELETE", "/policy/groups/minters", ""},
			{"POST", "/policy/rules", `{"repo":"x","principals":["peer"],"capabilities":["repo:read"]}`},
		} {
			k.expect(403, "ops", c[0], c[1], c[2])
		}

		k.expect(204, flow, "DELETE", "/api-keys/"+id, "")
		k.expect(401, worker, "GET", "/user/tokens", "")
	})
}

// A key with key:manage cannot make itself one that reaches the key or policy
// API, even if its owner may use them.
func TestUserTokens_KeepGlobalCapabilities(t *testing.T) {
	st := openTestStore(t)
	k := newKeyAPI(t, st)
	pol, err := policy.Parse([]byte(`{"combine": [
		{"repo": "*", "principals": ["kazw"], "capabilities": ["policy:admin"]},
		{"repo": "*", "principals": ["minter"], "capabilities": ["agent-key:manage", "policy:read", "key:manage"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(t.Context(), st, pol, 1, "test", ""); err != nil {
		t.Fatal(err)
	}
	_, narrow := k.create("kazw", "minter", `"key:manage","policy:read"`, "")
	for _, scopes := range []string{`["agent-key:manage"]`, `["*"]`, `[]`, `null`, `["repo:read","policy:admin"]`} {
		k.expect(403, narrow, "POST", "/user/tokens", `{"name":"n","scopes":`+scopes+`}`)
	}
	k.expect(403, narrow, "POST", "/user/tokens", `{"name":"n"}`)
	k.expect(201, narrow, "POST", "/user/tokens", `{"name":"n","scopes":["repo:read","policy:read"]}`)

	_, wide := k.create("kazw", "minter", `"key:manage","agent-key:manage"`, "")
	k.expect(201, wide, "POST", "/user/tokens", `{"name":"n","scopes":["agent-key:manage"]}`)
}
