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
	"strings"
	"testing"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func bundleRequest(project, game, job string, contents ...string) *combinev1.BeginWebBundleUploadRequest {
	m := &combinev1.WebBundleManifest{Launch: &combinev1.WebBundleLaunch{EntryPoint: "f0", Title: "Game"}}
	for i, c := range contents {
		m.Files = append(m.Files, &combinev1.WebBundleFile{Path: fmt.Sprintf("f%d", i), Sha256: bundleSum(c), Size: int64(len(c)), MediaType: "text/html"})
	}
	return &combinev1.BeginWebBundleUploadRequest{
		ProjectId: project, GameId: game, JobId: job, SourceSha: "0123456789abcdef0123456789abcdef01234567", Manifest: m,
	}
}

func bundleSum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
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
	begin := mustWire(t, bundleRequest("prj_1", "game_1", "job", "page", "wasm"))

	expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "bundle:prj_1/game_1", "principals": ["bot"], "capabilities": ["bundle:upload"]},
		{"repo": "bundle:prj_2/*", "principals": ["ops"], "capabilities": ["bundle:upload"]},
		{"repo": "*", "principals": ["adm"], "capabilities": ["repo:admin", "repo:write"]}
	]}`, nil)

	// Only for the game that a rule names.
	for _, user := range []string{"ops", "adm", "scoped", "kazw"} {
		if resp := expect(403, user, "POST", uploads, begin, nil); !strings.Contains(resp, "forbidden") {
			t.Errorf("%s: %s", user, resp)
		}
	}
	expect(403, "bot", "POST", uploads, mustWire(t, bundleRequest("prj_1", "game_2", "job", "page")), nil)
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
	if r := done.GetReceipt(); r.GetProjectId() != "prj_1" || r.GetGameId() != "game_1" || r.GetJobId() != "job" || len(r.GetDigest()) != 64 || !proto.Equal(&done, &again) {
		t.Errorf("receipts = %v, %v", &done, &again)
	}
	// A receipt is no more public than its upload.
	expect(403, "ops", "POST", path+"/complete", "", nil)

	refused(409, "job_conflict", "bot", "POST", uploads, mustWire(t, bundleRequest("prj_1", "game_1", "job", "other")))
	refused(422, "invalid_bundle", "bot", "POST", uploads, mustWire(t, bundleRequest("prj_1", "game_1", "job2")))
	refused(413, "too_large", "bot", "POST", uploads, mustWire(t, bundleRequest("prj_1", "game_1", "job2", make([]string, 257)...)))
	refused(413, "too_large", "bot", "POST", uploads, strings.Repeat(" ", maxBundleIndexBody+1))
	refused(400, "invalid_request", "bot", "POST", uploads, "nope")
	refused(400, "invalid_request", "bot", "POST", uploads, mustWire(t, bundleRequest("../x", "game_1", "job2", "page")))
	bad := bundleRequest("prj_1", "game_1", "job2", "page", "svg")
	bad.Manifest.Launch.Cover = "f1"
	expect(200, "bot", "POST", uploads, mustWire(t, bad), &up)
	path = uploads + "/" + up.GetUploadId()
	expect(200, "bot", "PUT", file("svg"), "svg", nil)
	refused(422, "invalid_cover", "bot", "POST", path+"/complete", "")

	expect(200, "root", "PUT", "/settings/web_bundle_budget", `{"value":"8"}`, nil)
	refused(507, "over_budget", "bot", "POST", uploads, mustWire(t, bundleRequest("prj_1", "game_1", "job3", "more")))
}

// Without a policy nobody may upload, unlike to repositories.
func TestBundleUploadAPI_LegacyMode(t *testing.T) {
	call := newPolicyAPI(t, nil)
	if code, body := call("kazw", "POST", "/bundles/uploads", mustWire(t, bundleRequest("prj_1", "game_1", "job", "page"))); code != 403 {
		t.Errorf("begin = %d: %s", code, body)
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
	_, body := do("POST", "", mustWire(t, bundleRequest("prj_1", "game_1", "job", "content")))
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
