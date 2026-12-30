package web

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	factoryv1 "github.com/Work-Fort/Proto/gen/go/workfort/factory/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/receipts"
	"github.com/Work-Fort/Combine/internal/domain"
)

var receiptTarget = domain.ImageTarget{FactoryID: "f1", NamespaceID: "n1", ImageRepoID: "i1"}

// receiptServices is a Nexus and a Factory where the bearers of readers may read.
type receiptServices struct {
	readers []string
	seen    []string
	down    bool
	commit  string
	digest  string
}

func (s *receiptServices) BuildJob(context.Context, string, string) (*domain.BuildJob, error) {
	return &domain.BuildJob{ID: "job", Attempt: 1, State: "done", ResolvedSourceCommit: s.commit, Sink: &domain.BuildSink{
		Type: "oci-image", Digest: s.digest, Image: &domain.BuildSinkImage{Target: receiptTarget, OutputKey: "image", MediaType: "m", ManifestDigest: "sha256:" + s.digest},
	}}, nil
}

func (s *receiptServices) Readable(_ context.Context, as domain.RegistryCredential, targets []domain.ImageTarget) ([]domain.ImageTarget, error) {
	s.seen = append(s.seen, as.Bearer())
	if s.down {
		return nil, errors.New("down")
	}
	if !slices.Contains(s.readers, as.Bearer()) {
		return nil, nil
	}
	return targets, nil
}

func (s *receiptServices) image() *domain.ContainerImage {
	return &domain.ContainerImage{
		Target: receiptTarget, Digest: "sha256:" + s.digest, MediaType: "m", SizeBytes: 5, PullRef: "r/team/app@sha256:" + s.digest,
		Tags: []domain.ImageTag{{Name: "v1", Protected: true}}, Claims: &domain.ImageClaims{Labels: map[string]string{"k": "v"}},
	}
}

func (s *receiptServices) Image(context.Context, domain.RegistryCredential, domain.ImageTarget, string) (*domain.ContainerImage, error) {
	return s.image(), nil
}

func (s *receiptServices) Repository(_ context.Context, _ domain.RegistryCredential, t domain.ImageTarget) (*domain.ImageRepository, error) {
	return &domain.ImageRepository{Target: t, Name: "app", FullName: "team/app"}, nil
}

func (s *receiptServices) Images(context.Context, domain.RegistryCredential, domain.ImageTarget, int, string) (*domain.ContainerImagePage, error) {
	return &domain.ContainerImagePage{Images: []*domain.ContainerImage{s.image()}, RegistryOrigin: "r"}, nil
}

// byToken signs in the bearer as a person of that name.
type byToken struct{}

func (byToken) Validate(_ context.Context, token string) (domain.Caller, error) {
	return domain.Caller{
		Subject: "sub-" + token, Username: token, AuthMethod: domain.AuthMethodOIDC, Type: domain.IdentityTypeUser,
		Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-" + token},
	}, nil
}

func TestBuildReceiptAPI(t *testing.T) {
	st := openTestStore(t)
	pol := mustPolicy(t, `{"combine": [
		{"repo": "team/app", "principals": ["ann", "bob", "eve"], "capabilities": ["repo:read"]},
		{"repo": "team/app", "principals": ["ann", "eve", "vic"], "capabilities": ["build_receipt:verify"]},
		{"repo": "team/*", "principals": ["owner"], "capabilities": ["*"]}
	]}`)
	if _, err := policy.Save(t.Context(), st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRepo(t.Context(), &domain.Repo{Name: "team/app", Private: true}); err != nil {
		t.Fatal(err)
	}
	repo, err := st.GetRepoByName(t.Context(), "team/app")
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("c", 40)
	services := &receiptServices{readers: []string{"ann", "bob", "vic", "owner"}, commit: commit, digest: strings.Repeat("a", 64)}
	service := receipts.New(receipts.Config{Store: st, Jobs: services, Factories: services})
	if err := service.RecordDispatch(t.Context(), domain.BuildDispatch{
		RepoID: repo.ID, NexusAuthority: "nexus.example.test", BuildJobID: "job", OutputKey: "image", Attempts: []int32{1}, CommitSHA: commit,
		WorkflowRef: "build.yml", WorkflowRevision: commit, BuilderIdentity: "builder", Target: receiptTarget,
	}); err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithStoreContext(t.Context(), st)
	ctx = policy.WithProviderContext(ctx, policy.NewProvider(st, nil, policy.Bootstrap{}))
	ctx = receipts.WithContext(ctx, service)
	router := newRoutes(ctx, NewHTTPAuth(HTTPAuthOptions{OIDCValidator: byToken{}, Store: st}), nil)
	do := func(caller, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, method, "/api/v1/repos/"+path, strings.NewReader(body))
		if caller != "" {
			r.Header.Set("Authorization", "Bearer "+caller)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	const verify = "team/app/build-receipts/verify"
	const request = `{"idempotency_key":"k","build_job_id":"job","attempt":1,"output_key":"image"}`

	refused := func(name, caller, method, path, body string, status int, code combinev1.BuildReceiptErrorCode, field string) {
		t.Helper()
		w := do(caller, method, path, body)
		var got combinev1.BuildReceiptError
		if err := wire.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != status || got.GetCode() != code || got.GetField() != field {
			t.Errorf("%s = %d %s, want %d %s %s", name, w.Code, w.Body, status, code, field)
		}
	}
	notFound := combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_BUILD_NOT_FOUND
	refused("not signed in", "", "POST", verify, request, 401, refusedSignIn, "")
	refused("only verify", "vic", "POST", verify, request, 404, refusedRepository, "")
	refused("no such repository", "ann", "POST", "team/none/build-receipts/verify", request, 404, refusedRepository, "")
	refused("only read", "bob", "POST", verify, request, 403, refusedPermission, "")
	refused(`"*" for some repositories`, "owner", "POST", verify, request, 403, refusedPermission, "")
	refused("no right in Factory", "eve", "POST", verify, request, 404, notFound, "")
	refused("no body", "ann", "POST", verify, `[]`, 400, refusedArgument, "body")
	refused("a commit from the caller", "ann", "POST", verify, `{"idempotency_key":"k","build_job_id":"job"}`, 400, refusedArgument, "attempt")
	refused("page size", "ann", "GET", "team/app/build-receipts?page_size=x", "", 400, refusedArgument, "page_size")

	var receipt combinev1.BuildReceipt
	w := do("ann", "POST", verify, request)
	if err := wire.Unmarshal(w.Body.Bytes(), &receipt); err != nil || w.Code != 201 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("verify = %d %s", w.Code, w.Body)
	}
	if receipt.GetRepoId() != strconv.FormatInt(repo.ID, 10) || receipt.GetCommitSha() != commit || receipt.GetDigest() != "sha256:"+services.digest || receipt.GetFactoryId() != "f1" {
		t.Errorf("receipt = %+v", &receipt)
	}
	if again := do("ann", "POST", verify, request); again.Code != 201 || again.Body.String() != w.Body.String() {
		t.Errorf("replay = %d %s", again.Code, again.Body)
	}
	if other := do("ann", "POST", verify, strings.Replace(request, `"k"`, `"k2"`, 1)); other.Code != 200 {
		t.Errorf("another key = %d %s", other.Code, other.Body)
	}
	services.digest = strings.Repeat("b", 64)
	refused("another image", "ann", "POST", verify, strings.Replace(request, `"k"`, `"k3"`, 1), 409, combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_OUTPUT_CONFLICT, "")

	one := "team/app/build-receipts/" + receipt.GetReceiptId()
	if w := do("bob", "GET", one, ""); w.Code != 200 {
		t.Errorf("get = %d %s", w.Code, w.Body)
	}
	refused("receipt without a right in Factory", "eve", "GET", one, "", 404, combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_RECEIPT_NOT_FOUND, "")

	// Reading the repository alone shows nothing of Factory.
	for path, shown := range map[string]string{
		"team/app/build-receipts?commit_sha=" + commit: receipt.GetReceiptId(),
		"team/app/image-repositories":                  "team/app",
	} {
		if w := do("bob", "GET", path, ""); w.Code != 200 || !strings.Contains(w.Body.String(), shown) {
			t.Errorf("%s = %d %s", path, w.Code, w.Body)
		}
		if w := do("eve", "GET", path, ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "{}" {
			t.Errorf("%s without a right in Factory = %d %s", path, w.Code, w.Body)
		}
		refused(path+" without repo:read", "vic", "GET", path, "", 404, refusedRepository, "")
	}
	const images = "team/app/image-repositories/f1/i1/images"
	var page factoryv1.ListImagesResponse
	if w := do("bob", "GET", images, ""); w.Code != 200 || wire.Unmarshal(w.Body.Bytes(), &page) != nil || !page.GetImages()[0].GetTags()[0].GetProtected() || page.GetImages()[0].GetClientMetadata().GetLabels()["k"] != "v" {
		t.Errorf("images = %d %s", w.Code, w.Body)
	}
	refused("images without a right in Factory", "eve", "GET", images, "", 404, refusedRepository, "")
	refused("images that nothing here published", "bob", "GET", "team/app/image-repositories/f1/i2/images", "", 404, refusedRepository, "")

	services.down = true
	for _, path := range []string{one, "team/app/build-receipts", "team/app/build-receipts/none", "team/app/image-repositories"} {
		refused(path+" with Factory down", "bob", "GET", path, "", 503, refusedUnavailable, "")
	}

	// An API key is only for Combine.
	r := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
	r.Header.Set("Authorization", "Bearer cbk_secret")
	for _, who := range []domain.Caller{{AuthMethod: domain.AuthMethodOIDC}, {AuthMethod: "api_key"}} {
		if c := registryCredential(r, who); c.Bearer() != "" {
			t.Errorf("%+v: an API key would go to Factory", who)
		}
	}
}

// The daemon serves NewRouter, where a request has only what NewContextHandler gives it.
func TestBuildReceiptRouteThroughRouter(t *testing.T) {
	st := openTestStore(t)
	pol := mustPolicy(t, `{"combine": [{"repo": "team/app", "principals": ["ann"], "capabilities": ["repo:read"]}]}`)
	if _, err := policy.Save(t.Context(), st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRepo(t.Context(), &domain.Repo{Name: "team/app", Private: true}); err != nil {
		t.Fatal(err)
	}
	services := &receiptServices{}
	ctx := domain.WithStoreContext(t.Context(), st)
	ctx = policy.WithProviderContext(ctx, policy.NewProvider(st, nil, policy.Bootstrap{}))
	ctx = receipts.WithContext(ctx, receipts.New(receipts.Config{Store: st, Jobs: services, Factories: services}))
	router := NewRouter(ctx, NewHTTPAuth(HTTPAuthOptions{OIDCValidator: byToken{}, Store: st}))

	r := httptest.NewRequestWithContext(t.Context(), "GET", "/api/v1/repos/team/app/build-receipts", nil)
	r.Header.Set("Authorization", "Bearer ann")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Errorf("build receipts = %d %s, want 200", w.Code, w.Body)
	}
}
