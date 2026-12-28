package web

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
)

func bundleRequest(project, app, job string, contents ...string) *combinev1.BeginWebBundleUploadRequest {
	m := &combinev1.WebBundleManifest{Launch: &combinev1.WebBundleLaunch{EntryPoint: "f0", Title: "App"}}
	for i, c := range contents {
		m.Files = append(m.Files, &combinev1.WebBundleFile{Path: fmt.Sprintf("f%d", i), Sha256: bundleSum(c), Size: int64(len(c)), MediaType: "text/html"})
	}
	return &combinev1.BeginWebBundleUploadRequest{
		ProjectId: project, GameId: app, JobId: job, SourceSha: "0123456789abcdef0123456789abcdef01234567", Manifest: m,
	}
}

func bundleSum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// gameIDKey matches the field name only, as a value may be "game_id" too.
var gameIDKey = regexp.MustCompile(`"game_id"\s*:`)

// wantNoGameID checks that an answer leaves out the deprecated game_id field.
func wantNoGameID(t *testing.T, body string) {
	t.Helper()
	if gameIDKey.MatchString(body) {
		t.Errorf("the answer has game_id: %s", body)
	}
}

func mustWire(t *testing.T, m proto.Message) string {
	t.Helper()
	b, err := wire.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBundleUploadAPI(t *testing.T) {
	call := newPolicyAPI(t, []string{"root"})
	expect := func(want int, user, method, path, body string, into proto.Message) string {
		t.Helper()
		got, resp := call(user, method, path, body)
		wantNoGameID(t, resp)
		if got != want {
			t.Fatalf("%s %s %s = %d, want %d: %s", user, method, path, got, want, resp)
		}
		if into != nil {
			if err := wire.Unmarshal([]byte(resp), into); err != nil {
				t.Fatalf("%s: %v", resp, err)
			}
		}
		return resp
	}
	refused := func(want int, code, user, method, path, body string) {
		t.Helper()
		var e combinev1.WebBundleError
		if expect(want, user, method, path, body, &e); e.GetCode() != code || e.GetMessage() == "" {
			t.Errorf("%s %s = %v, want code %s", method, path, &e, code)
		}
	}
	const uploads = "/bundles/uploads"
	begin := mustWire(t, bundleRequest("prj_1", "app_1", "job", "page", "wasm"))

	expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "bundle:prj_1/app_1", "principals": ["bot"], "capabilities": ["bundle:upload"]},
		{"repo": "bundle:prj_2/*", "principals": ["ops"], "capabilities": ["bundle:upload"]},
		{"repo": "*", "principals": ["adm"], "capabilities": ["repo:admin", "repo:write"]}
	]}`, nil)

	// Only for the app that a rule names.
	for _, user := range []string{"ops", "adm", "scoped", "kazw"} {
		if resp := expect(403, user, "POST", uploads, begin, nil); !strings.Contains(resp, "forbidden") {
			t.Errorf("%s: %s", user, resp)
		}
	}
	expect(403, "bot", "POST", uploads, mustWire(t, bundleRequest("prj_1", "app_2", "job", "page")), nil)
	expect(401, "nobody", "POST", uploads, begin, nil)

	var up combinev1.BeginWebBundleUploadResponse
	if resp := expect(200, "bot", "POST", uploads, begin, &up); !strings.Contains(resp, `"upload_id"`) || len(up.GetMissingSha256()) != 2 {
		t.Fatalf("begin = %s", resp)
	}
	path := uploads + "/" + up.GetUploadId()
	file := func(content string) string { return path + "/files/" + bundleSum(content) }
	// Someone else's permission does not reach this upload.
	expect(403, "ops", "PUT", file("page"), "page", nil)
	expect(403, "ops", "POST", path+"/complete", "", nil)

	refused(422, "hash_mismatch", "bot", "PUT", file("page"), "pagE")
	refused(404, "unknown_file", "bot", "PUT", file("other"), "other")
	refused(404, "upload_not_found", "bot", "PUT", uploads+"/upl_x/files/"+bundleSum("page"), "page")
	refused(404, "upload_not_found", "bot", "POST", uploads+"/upl_x/complete", "")
	var stored combinev1.UploadWebBundleFileResponse
	if expect(200, "bot", "PUT", file("page"), "page", &stored); stored.GetSize() != 4 || stored.GetSha256() != bundleSum("page") {
		t.Errorf("stored = %v", &stored)
	}
	refused(409, "missing_files", "bot", "POST", path+"/complete", "")
	expect(200, "bot", "PUT", file("wasm"), "wasm", nil)
	var done, again combinev1.CompleteWebBundleUploadResponse
	expect(200, "bot", "POST", path+"/complete", "", &done)
	expect(200, "bot", "POST", path+"/complete", "", &again)
	if r := done.GetReceipt(); r.GetProjectId() != "prj_1" || r.GetAppId() != "app_1" || r.GetGameId() != "" || r.GetJobId() != "job" || len(r.GetDigest()) != 64 || !proto.Equal(&done, &again) {
		t.Errorf("receipts = %v, %v", &done, &again)
	}
	// A receipt is no more public than its upload.
	expect(403, "ops", "POST", path+"/complete", "", nil)

	var conflict combinev1.WebBundleError
	expect(409, "bot", "POST", uploads, mustWire(t, bundleRequest("prj_1", "app_1", "job", "other")), &conflict)
	if conflict.GetCode() != "job_conflict" || !proto.Equal(conflict.GetExistingReceipt(), done.GetReceipt()) {
		t.Errorf("conflict = %v, want the receipt %v", &conflict, done.GetReceipt())
	}
	refused(422, "invalid_bundle", "bot", "POST", uploads, mustWire(t, bundleRequest("prj_1", "app_1", "job2")))
	refused(413, "too_large", "bot", "POST", uploads, mustWire(t, bundleRequest("prj_1", "app_1", "job2", make([]string, 257)...)))
	refused(413, "too_large", "bot", "POST", uploads, strings.Repeat(" ", maxBundleIndexBody+1))
	refused(400, "invalid_request", "bot", "POST", uploads, "nope")
	refused(400, "invalid_request", "bot", "POST", uploads, mustWire(t, bundleRequest("../x", "app_1", "job2", "page")))
	bad := bundleRequest("prj_1", "app_1", "job2", "page", "svg")
	bad.Manifest.Launch.Cover = "f1"
	expect(200, "bot", "POST", uploads, mustWire(t, bad), &up)
	path = uploads + "/" + up.GetUploadId()
	expect(200, "bot", "PUT", file("svg"), "svg", nil)
	refused(422, "invalid_cover", "bot", "POST", path+"/complete", "")

	expect(200, "root", "PUT", "/settings/web_bundle_budget", `{"value":"8"}`, nil)
	refused(507, "over_budget", "bot", "POST", uploads, mustWire(t, bundleRequest("prj_1", "app_1", "job3", "more")))
}

func TestBundlePromotionAPI(t *testing.T) {
	st := openTestStore(t)
	// adm is in the team that owns prj_1, boss in another.
	if err := st.ReplaceTeamDirectory(t.Context(), "e", []domain.Team{
		{
			ID: "t1", Slug: "red", Members: []domain.TeamMember{{Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-adm"}, Username: "adm"}},
			Projects: []domain.TeamProject{{ID: "prj_1", Name: "One"}},
		},
		{
			ID: "t2", Slug: "blue", Members: []domain.TeamMember{{Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-boss"}, Username: "boss"}},
			Projects: []domain.TeamProject{{ID: "prj_2", Name: "Two"}},
		},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}, HiveTeams: true}, log.New(io.Discard))
	expect := func(want int, user, method, path, body string, into proto.Message) string {
		t.Helper()
		got, resp := call(user, method, path, body)
		wantNoGameID(t, resp)
		if got != want {
			t.Fatalf("%s %s %s = %d, want %d: %s", user, method, path, got, want, resp)
		}
		if into != nil {
			if err := wire.Unmarshal([]byte(resp), into); err != nil {
				t.Fatalf("%s: %v", resp, err)
			}
		}
		return resp
	}
	refused := func(want int, code, user, method, path, body string) *combinev1.WebBundleError {
		t.Helper()
		var e combinev1.WebBundleError
		if expect(want, user, method, path, body, &e); e.GetCode() != code || e.GetMessage() == "" {
			t.Errorf("%s %s = %v, want code %s", method, path, &e, code)
		}
		return &e
	}
	// No access is the usual permission error, never a WebBundleError.
	forbidden := func(user, method, path, body string) {
		t.Helper()
		if resp := expect(403, user, method, path, body, nil); strings.TrimSpace(resp) != `{"error":"forbidden"}` {
			t.Errorf("%s %s %s = %s", user, method, path, resp)
		}
	}
	expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "bundle:prj_1/*", "principals": ["bot"], "capabilities": ["bundle:upload"]},
		{"repo": "bundle:prj_1/app_1", "principals": ["ops"], "capabilities": ["bundle:promote"]},
		{"repo": "bundle:*", "principals": ["kazw"], "capabilities": ["bundle:read"]},
		{"repo": "*", "principals": ["kazw"], "capabilities": ["repo:admin", "repo:write", "repo:read"]}
	]}`, nil)

	var up combinev1.BeginWebBundleUploadResponse
	expect(200, "bot", "POST", "/bundles/uploads", mustWire(t, bundleRequest("prj_1", "app_1", "job", "page")), &up)
	path := "/bundles/uploads/" + up.GetUploadId()
	expect(200, "bot", "PUT", path+"/files/"+bundleSum("page"), "page", nil)
	var done combinev1.CompleteWebBundleUploadResponse
	expect(200, "bot", "POST", path+"/complete", "", &done)

	const promotions, live = "/bundles/promotions", "/bundles/promotions/prj_1/app_1/live"
	request := func(prior int64, change func(*combinev1.WebBundleReleaseTarget)) string {
		target := &combinev1.WebBundleReleaseTarget{
			ProjectId: "prj_1", AppId: "app_1", Channel: "live", ExpectedPriorRevision: &prior,
			SourceSha: done.GetReceipt().GetSourceSha(), Digest: done.GetReceipt().GetDigest(),
		}
		if change != nil {
			change(target)
		}
		return mustWire(t, &combinev1.PromoteWebBundleRequest{Target: target})
	}

	// Uploading gives no right to promote, nor does access to repositories or to
	// the app; promoting gives none to upload.
	for _, user := range []string{"bot", "kazw", "adm", "boss", "scoped"} {
		forbidden(user, "POST", promotions, request(0, nil))
	}
	forbidden("ops", "POST", promotions, request(0, func(r *combinev1.WebBundleReleaseTarget) { r.AppId = "app_2" }))
	forbidden("ops", "POST", "/bundles/uploads", mustWire(t, bundleRequest("prj_1", "app_1", "job2", "page")))
	expect(401, "nobody", "POST", promotions, request(0, nil), nil)

	// Before and after a promotion, those without access get the same answer.
	strangers := func() {
		t.Helper()
		for _, user := range []string{"bot", "kazw", "boss", "scoped"} {
			forbidden(user, "GET", live, "")
		}
		forbidden("ops", "GET", promotions+"/prj_1/app_2/live", "")
		forbidden("adm", "GET", promotions+"/prj_2/app_1/live", "")
		expect(401, "nobody", "GET", live, "", nil)
	}
	strangers()
	refused(404, "not_promoted", "ops", "GET", live, "")
	refused(404, "not_promoted", "adm", "GET", live, "")
	if e := refused(409, "stale_revision", "ops", "POST", promotions, request(3, nil)); e.GetCurrentPromotion() != nil {
		t.Errorf("current promotion = %v", e.GetCurrentPromotion())
	}
	refused(422, "no_receipt", "ops", "POST", promotions, request(0, func(r *combinev1.WebBundleReleaseTarget) { r.Digest = bundleSum("x") }))
	refused(400, "invalid_request", "ops", "POST", promotions, request(0, func(r *combinev1.WebBundleReleaseTarget) { r.ExpectedPriorRevision = nil }))
	refused(400, "invalid_request", "ops", "POST", promotions, "nope")
	// Refused before any check of permissions.
	refused(400, "invalid_request", "bot", "POST", promotions, request(0, func(r *combinev1.WebBundleReleaseTarget) { r.GameId = "app_2" }))
	refused(400, "invalid_request", "ops", "POST", promotions, strings.Repeat(" ", maxPromoteBody+1))
	refused(400, "invalid_request", "ops", "GET", promotions+"/prj_1/app_1/Live", "")

	var first, again combinev1.PromoteWebBundleResponse
	expect(200, "ops", "POST", promotions, request(0, nil), &first)
	expect(200, "ops", "POST", promotions, request(0, func(r *combinev1.WebBundleReleaseTarget) { r.AppId, r.GameId = "", r.AppId }), &again)
	if p := first.GetPromotion(); p.GetRevision() != 1 || p.GetAppId() != "app_1" || p.GetGameId() != "" || !proto.Equal(&first, &again) {
		t.Errorf("promotions = %v, %v", &first, &again)
	}
	if e := refused(409, "stale_revision", "ops", "POST", promotions, request(5, nil)); !proto.Equal(e.GetCurrentPromotion(), first.GetPromotion()) {
		t.Errorf("current promotion = %v", e.GetCurrentPromotion())
	}
	for _, user := range []string{"ops", "adm", "root"} {
		var got combinev1.WebBundlePromotion
		if expect(200, user, "GET", live, "", &got); !proto.Equal(&got, first.GetPromotion()) {
			t.Errorf("%s reads %v, want %v", user, &got, first.GetPromotion())
		}
	}
	strangers()
}

// Without a policy nobody may upload or promote, unlike to repositories.
func TestBundleUploadAPI_LegacyMode(t *testing.T) {
	call := newPolicyAPI(t, nil)
	if code, body := call("kazw", "POST", "/bundles/uploads", mustWire(t, bundleRequest("prj_1", "app_1", "job", "page"))); code != 403 {
		t.Errorf("begin = %d: %s", code, body)
	}
	prior := int64(0)
	if code, body := call("kazw", "POST", "/bundles/promotions", mustWire(t, &combinev1.PromoteWebBundleRequest{Target: &combinev1.WebBundleReleaseTarget{
		ProjectId: "prj_1", AppId: "app_1", Channel: "live", ExpectedPriorRevision: &prior,
		SourceSha: "0123456789abcdef0123456789abcdef01234567", Digest: bundleSum("x"),
	}})); code != 403 {
		t.Errorf("promote = %d: %s", code, body)
	}
	if code, body := call("kazw", "GET", "/bundles/promotions/prj_1/app_1/live", ""); code != 403 {
		t.Errorf("read = %d: %s", code, body)
	}
}

// A client that breaks off gets nothing stored and can send the file again.
func TestBundleUploadCutOff(t *testing.T) {
	router := newPolicyRouter(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}}, backend.BackendConfig{}, log.New(io.Discard))
	srv := httptest.NewServer(router)
	defer srv.Close()
	do := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), method, srv.URL+"/api/v1/bundles/uploads"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer root")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	_, body := do("POST", "", mustWire(t, bundleRequest("prj_1", "app_1", "job", "content")))
	var up combinev1.BeginWebBundleUploadResponse
	if err := wire.Unmarshal([]byte(body), &up); err != nil {
		t.Fatal(err)
	}
	file := "/" + up.GetUploadId() + "/files/" + bundleSum("content")

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "PUT /api/v1/bundles/uploads%s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer root\r\nContent-Length: 7\r\n\r\ncont", file); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("cut-off upload = %d", resp.StatusCode)
	}

	// Twice on one connection: the read deadline must not outlive a request.
	for range 2 {
		if code, body := do("PUT", file, "content"); code != http.StatusOK {
			t.Errorf("upload = %d: %s", code, body)
		}
	}
	if code, body := do("POST", "/"+up.GetUploadId()+"/complete", ""); code != http.StatusOK {
		t.Errorf("complete = %d: %s", code, body)
	}
}
