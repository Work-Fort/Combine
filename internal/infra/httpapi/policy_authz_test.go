package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policyfile"
	"github.com/Work-Fort/Combine/tests/testports"
)

type mapTokenValidator struct {
	tokens map[string]domain.Caller
}

func (m *mapTokenValidator) Validate(_ context.Context, tok string) (domain.Caller, error) {
	if id, ok := m.tokens[tok]; ok {
		return id, nil
	}
	return domain.Caller{}, auth.ErrInvalidToken
}

func TestHTTPPolicyAuthz_And_HotReload(t *testing.T) {
	st := openTestStore(t)
	dp := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataPath = dp

	policyPath := filepath.Join(dp, "permissions.hujson")
	initialPolicy := `{
		"groups": {
			"admin": ["alice"],
			"bots": ["agent-alpha"],
		},
		"combine": [
			{"repo": "*", "principals": ["group:admin"], "capabilities": ["*"]},
			{
				"repo": "workfort/*",
				"principals": ["group:bots"],
				"capabilities": ["repo:read", "pr:read", "pr:merge"],
				"branches": ["feat/*"],
			},
		],
	}`
	if err := os.WriteFile(policyPath, []byte(initialPolicy), 0o644); err != nil {
		t.Fatalf("write initial policy: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rel, err := policy.NewReloader(ctx, watchPolicyFile(t, policyPath, 20*time.Millisecond))
	if err != nil {
		t.Fatalf("NewReloader: %v", err)
	}
	defer rel.Close()

	logger := log.Default()
	be := backend.New(ctx, st, backend.BackendConfig{
		Ports: testports.New(dp),
	}, logger)

	validator := &mapTokenValidator{
		tokens: map[string]domain.Caller{
			"alice-tok":    {Subject: "sub-alice", Username: "alice", Name: "Alice", AuthMethod: "oidc"},
			"agent-tok":    {Subject: "sub-agent", Username: "agent-alpha", Name: "Agent Alpha", AuthMethod: "oidc"},
			"outsider-tok": {Subject: "sub-out", Username: "outsider", Name: "Outsider", AuthMethod: "oidc"},
		},
	}
	ha := NewHTTPAuth(HTTPAuthOptions{OIDCValidator: validator, Store: st})

	routerCtx := config.WithContext(ctx, cfg)
	routerCtx = backend.WithContext(routerCtx, be)
	routerCtx = domain.WithStoreContext(routerCtx, st)
	routerCtx = log.WithContext(routerCtx, logger)
	routerCtx = policy.WithProviderContext(routerCtx, policy.NewProvider(st, rel, policy.Bootstrap{}))
	router := NewRouter(routerCtx, ha)

	doReq := func(method, path, tok string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequestWithContext(context.Background(), method, path, rdr)
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Default deny: outsider cannot create or list repos.
	if rec := doReq(http.MethodPost, "/api/v1/repos", "outsider-tok", map[string]any{"name": "workfort/combine"}); rec.Code != http.StatusForbidden {
		t.Fatalf("outsider POST /repos status = %d, want 403", rec.Code)
	}

	// 2. Admin can create both "workfort/combine" and "private/secret".
	if rec := doReq(http.MethodPost, "/api/v1/repos", "alice-tok", map[string]any{"name": "workfort/combine"}); rec.Code != http.StatusCreated {
		t.Fatalf("alice create workfort/combine status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPost, "/api/v1/repos", "alice-tok", map[string]any{"name": "private/secret"}); rec.Code != http.StatusCreated {
		t.Fatalf("alice create private/secret status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 3. GET /repos filters by repo:read (agent-alpha only sees workfort/combine).
	listRec := doReq(http.MethodGet, "/api/v1/repos", "agent-tok", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("agent GET /repos status = %d", listRec.Code)
	}
	var repos []repoResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &repos); err != nil {
		t.Fatalf("decode repos: %v", err)
	}
	if len(repos) != 1 || repos[0].Name != "workfort/combine" {
		t.Fatalf("expected only [workfort/combine] for agent-alpha, got %+v", repos)
	}

	// 4. Branch-scoped pr:merge: PR targeting "master" is forbidden for agent-alpha; "feat/v2" passes branch check (hits 409 conflict since branch doesn't exist, proving policy allowed it!).
	wfRepo, err := st.GetRepoByName(ctx, "workfort/combine")
	if err != nil {
		t.Fatalf("GetRepoByName: %v", err)
	}
	aliceIdent, err := st.GetIdentityByUsername(ctx, "alice")
	if err != nil {
		t.Fatalf("GetIdentityByUsername: %v", err)
	}
	prMaster := &domain.PullRequest{
		RepoID:       wfRepo.ID,
		AuthorID:     aliceIdent.ID,
		Title:        "merge to master",
		SourceBranch: "feat/a",
		TargetBranch: "master",
		Status:       domain.PullRequestStatusOpen,
	}
	if err := st.CreatePullRequest(ctx, prMaster); err != nil {
		t.Fatalf("CreatePullRequest master: %v", err)
	}
	if rec := doReq(http.MethodPost, fmt.Sprintf("/api/v1/repos/workfort/combine/pulls/%d/merge", prMaster.Number), "agent-tok", map[string]any{"merge_method": "merge"}); rec.Code != http.StatusForbidden {
		t.Fatalf("agent merge to master status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}

	prFeat := &domain.PullRequest{
		RepoID:       wfRepo.ID,
		AuthorID:     aliceIdent.ID,
		Title:        "merge to feat/v2",
		SourceBranch: "feat/a",
		TargetBranch: "feat/v2",
		Status:       domain.PullRequestStatusOpen,
	}
	if err := st.CreatePullRequest(ctx, prFeat); err != nil {
		t.Fatalf("CreatePullRequest feat: %v", err)
	}
	if rec := doReq(http.MethodPost, fmt.Sprintf("/api/v1/repos/workfort/combine/pulls/%d/merge", prFeat.Number), "agent-tok", map[string]any{"merge_method": "merge"}); rec.Code == http.StatusForbidden {
		t.Fatalf("agent merge to feat/v2 was unexpectedly forbidden: %s", rec.Body.String())
	}

	// 5. Scoped cbk_ token narrows even admin caller.
	plain, prefix, hashHex, err := domain.GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey: %v", err)
	}
	if _, err := st.CreateAPIKey(ctx, &domain.APIKey{
		IdentityID: aliceIdent.ID,
		Name:       "read-only-key",
		KeyPrefix:  prefix,
		KeyHash:    hashHex,
		Scopes:     []string{"repo:read"},
	}); err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	if rec := doReq(http.MethodGet, "/api/v1/repos/workfort/combine", plain, nil); rec.Code != http.StatusOK {
		t.Fatalf("scoped read key GET /repos status = %d, want 200", rec.Code)
	}
	if rec := doReq(http.MethodPatch, "/api/v1/repos/workfort/combine", plain, map[string]any{"description": "nope"}); rec.Code != http.StatusForbidden {
		t.Fatalf("scoped read key PATCH /repos status = %d, want 403", rec.Code)
	}

	// Unpublishing an upstream branch needs repo:admin or pr:write, like publishing.
	unpublish := map[string]any{"upstream_branch": "feat/x", "expected_sha": "0123456789abcdef0123456789abcdef01234567"}
	for _, tok := range []string{"outsider-tok", "agent-tok", plain} {
		if rec := doReq(http.MethodPost, "/api/v1/repos/workfort/combine/upstream/unpublish", tok, unpublish); rec.Code != http.StatusForbidden {
			t.Fatalf("unpublish as %s status = %d, want 403 (body=%s)", tok, rec.Code, rec.Body.String())
		}
	}
	// Permitted: it gets as far as the repository having no upstream.
	if rec := doReq(http.MethodPost, "/api/v1/repos/workfort/combine/upstream/unpublish", "alice-tok", unpublish); rec.Code != http.StatusBadRequest {
		t.Fatalf("unpublish as alice status = %d, want 400 for no upstream (body=%s)", rec.Code, rec.Body.String())
	}

	// 6. Hot-reload via atomic rename grants outsider repo:read on private/* without restarting router.
	updatedPolicy := `{
		"groups": {"admin": ["alice"]},
		"combine": [
			{"repo": "*", "principals": ["group:admin"], "capabilities": ["*"]},
			{"repo": "private/*", "principals": ["outsider"], "capabilities": ["repo:read"]},
		],
	}`
	tmpFile := filepath.Join(dp, ".tmp-permissions")
	if err := os.WriteFile(tmpFile, []byte(updatedPolicy), 0o644); err != nil {
		t.Fatalf("write tmp policy: %v", err)
	}
	if err := os.Rename(tmpFile, policyPath); err != nil {
		t.Fatalf("rename policy: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rec := doReq(http.MethodGet, "/api/v1/repos/private/secret", "outsider-tok", nil); rec.Code == http.StatusOK {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("outsider was not granted repo:read after policy hot-reload")
}

func watchPolicyFile(t *testing.T, path string, debounce time.Duration) *policyfile.File {
	t.Helper()
	file, err := policyfile.Watch(path, debounce)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	return file
}
