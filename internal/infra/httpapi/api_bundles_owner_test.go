package web

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func TestBeginBundleUploadForOwner(t *testing.T) {
	var logged bytes.Buffer
	call := newPolicyAPIOn(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}, SuperAdmins: []string{"sub-boss"}}, log.NewWithOptions(&logged, log.Options{Formatter: log.JSONFormatter}))
	begin := func(caller, job, kind, id string) (int, string) {
		t.Helper()
		req := bundleRequest("prj_1", "app_1", job, "page")
		req.Owner = &combinev1.UploadOwner{Kind: kind, Id: id}
		return call(caller, "POST", "/bundles/uploads", mustWire(t, req))
	}
	if code, body := call("root", "PUT", "/policy", `{"combine": [
			{"repo": "*", "principals": ["bot"], "capabilities": ["bundle:upload-for-owner"]},
			{"repo": "*", "principals": ["kazw"], "capabilities": ["*"]},
			{"repo": "bundle:prj_1/app_1", "principals": ["ops", "sub-ann", "builder", "group:oidc"], "capabilities": ["bundle:upload"]}
		]}`); code != 200 {
		t.Fatalf("policy = %d: %s", code, body)
	}

	for job, owner := range map[string][2]string{"job-user": {"user", "sub-ann"}, "job-agent": {"agent", "builder"}} {
		logged.Reset()
		if code, body := begin("bot", job, owner[0], owner[1]); code != 200 || !strings.Contains(body, `"upload_id"`) {
			t.Errorf("%v = %d: %s", owner, code, body)
		}
		for _, want := range []string{`"principal":"sub-bot"`, `"owner":"` + owner[0] + ":" + owner[1] + `"`, `"job_id":"` + job + `"`} {
			if !strings.Contains(logged.String(), want) {
				t.Errorf("log lacks %s: %s", want, &logged)
			}
		}
	}

	// Refused without an owner too: the capability allows nothing by itself.
	code, forbidden := call("bot", "POST", "/bundles/uploads", mustWire(t, bundleRequest("prj_1", "app_1", "job", "page")))
	if code != 403 || !strings.Contains(forbidden, "forbidden") {
		t.Fatalf("no owner = %d: %s", code, forbidden)
	}
	for name, c := range map[string][3]string{
		"caller only holds bundle:upload": {"ops", "user", "sub-ann"},
		"caller holds *":                  {"kazw", "user", "sub-ann"},
		"caller is a bootstrap admin":     {"root", "user", "sub-ann"},
		"caller is a super admin":         {"boss", "user", "sub-ann"},
		"unknown owner":                   {"bot", "user", "sub-x"},
		"owner only in an OIDC group":     {"bot", "user", "sub-oidc"},
		"owner is a super admin":          {"bot", "user", "sub-boss"},
		"owner is a bootstrap admin":      {"bot", "user", "root"},
		"bad kind":                        {"bot", "service", "sub-ann"},
		"no kind":                         {"bot", "", "sub-ann"},
		"empty ID":                        {"bot", "user", ""},
		"untrimmed ID":                    {"bot", "user", " sub-ann"},
		"empty owner":                     {"bot", "", ""},
	} {
		if code, body := begin(c[0], "job", c[1], c[2]); code != 403 || body != forbidden {
			t.Errorf("%s = %d: %q, want 403: %q", name, code, body, forbidden)
		}
	}

	// Without an owner nothing changes.
	logged.Reset()
	if code, body := call("ops", "POST", "/bundles/uploads", mustWire(t, bundleRequest("prj_1", "app_1", "job-self", "page"))); code != 200 {
		t.Errorf("own upload = %d: %s", code, body)
	}
	if !strings.Contains(logged.String(), `"principal":"sub-ops"`) || strings.Contains(logged.String(), `"owner"`) {
		t.Errorf("log = %s", &logged)
	}
}

// Without a policy nobody may name an owner.
func TestBeginBundleUploadForOwner_LegacyMode(t *testing.T) {
	req := bundleRequest("prj_1", "app_1", "job", "page")
	req.Owner = &combinev1.UploadOwner{Kind: "user", Id: "sub-ann"}
	if code, body := newPolicyAPI(t, nil)("kazw", "POST", "/bundles/uploads", mustWire(t, req)); code != 403 {
		t.Errorf("begin = %d: %s", code, body)
	}
}

func TestBundleUploadSession(t *testing.T) {
	st := openTestStore(t)
	var logged bytes.Buffer
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.NewWithOptions(&logged, log.Options{Formatter: log.JSONFormatter}))
	expect := func(want int, caller, method, path, body string) string {
		t.Helper()
		code, resp := call(caller, method, path, body)
		if code != want || code == 403 && !strings.Contains(resp, "forbidden") {
			t.Errorf("%s %s %s = %d, want %d: %s", caller, method, path, code, want, resp)
		}
		return resp
	}
	// Everyone here may upload to the app, or name an owner who may.
	setPolicy := func(uploaders string) {
		t.Helper()
		expect(200, "root", "PUT", "/policy", `{"combine": [
			{"repo": "*", "principals": ["bot", "adm"], "capabilities": ["bundle:upload-for-owner"]},
			{"repo": "bundle:prj_1/app_1", "principals": [`+uploaders+`], "capabilities": ["bundle:upload"]}
		]}`)
	}
	const everyone = `"ops", "kazw", "sub-ann"`
	setPolicy(everyone)
	begin := func(caller, job string, owner *combinev1.UploadOwner) string {
		t.Helper()
		req := bundleRequest("prj_1", "app_1", job, "page-"+job, "wasm-"+job)
		req.Owner = owner
		var up combinev1.BeginWebBundleUploadResponse
		if err := wire.Unmarshal([]byte(expect(200, caller, "POST", "/bundles/uploads", mustWire(t, req))), &up); err != nil {
			t.Fatal(err)
		}
		return "/bundles/uploads/" + up.GetUploadId()
	}
	put := func(want int, caller, path, content string) {
		t.Helper()
		expect(want, caller, "PUT", path+"/files/"+bundleSum(content), content)
	}
	complete := func(want int, caller, path string) {
		t.Helper()
		expect(want, caller, "POST", path+"/complete", "")
	}
	ann := &combinev1.UploadOwner{Kind: "user", Id: "sub-ann"}

	// Only the caller that began an upload continues it, with or without owner.
	for job, c := range map[string]struct {
		caller string
		owner  *combinev1.UploadOwner
		log    string
	}{
		"own":   {"ops", nil, ""},
		"owner": {"bot", ann, `"owner":"user:sub-ann"`},
	} {
		path := begin(c.caller, job, c.owner)
		put(200, c.caller, path, "page-"+job)
		for _, other := range []string{"ops", "kazw", "bot", "adm", "root"} {
			if other != c.caller {
				put(403, other, path, "wasm-"+job)
				complete(403, other, path)
			}
		}
		put(200, c.caller, path, "wasm-"+job)
		logged.Reset()
		complete(200, c.caller, path)
		for _, want := range []string{"web bundle upload completed", `"principal":"sub-` + c.caller + `"`, `"job_id":"` + job + `"`, c.log} {
			if !strings.Contains(logged.String(), want) {
				t.Errorf("%s: log lacks %s: %s", job, want, &logged)
			}
		}
		if c.owner == nil && strings.Contains(logged.String(), `"owner"`) {
			t.Errorf("%s: log names an owner: %s", job, &logged)
		}
		// The receipt is bound like the upload.
		complete(200, c.caller, path)
		complete(403, "kazw", path)
	}

	// Revoking the grant stops the next file and Complete, until it is back.
	revoked := map[string]string{"ops": begin("ops", "revoked-own", nil), "bot": begin("bot", "revoked-owner", ann)}
	jobs := map[string]string{"ops": "revoked-own", "bot": "revoked-owner"}
	for caller, path := range revoked {
		put(200, caller, path, "page-"+jobs[caller])
	}
	setPolicy(`"kazw"`)
	for caller, path := range revoked {
		put(403, caller, path, "wasm-"+jobs[caller])
		complete(403, caller, path)
	}
	setPolicy(everyone)
	for caller, path := range revoked {
		put(200, caller, path, "wasm-"+jobs[caller])
	}
	setPolicy(`"kazw"`)
	for caller, path := range revoked {
		complete(403, caller, path)
	}
	setPolicy(everyone)
	for caller, path := range revoked {
		complete(200, caller, path)
	}

	// Nobody continues an upload from before the caller was recorded, but its
	// job can begin again.
	if err := st.CreateWebBundleUpload(t.Context(), &domain.WebBundleUpload{
		ID: "upl_old", WebBundleJob: domain.WebBundleJob{ProjectID: "prj_1", GameID: "app_1", JobID: "old"},
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
		Files: []domain.WebBundleContent{{SHA256: bundleSum("page-old"), Size: 8}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, caller := range []string{"ops", "bot", "root"} {
		put(403, caller, "/bundles/uploads/upl_old", "page-old")
		complete(403, caller, "/bundles/uploads/upl_old")
	}
	path := begin("ops", "old", nil)
	put(200, "ops", path, "page-old")
	put(200, "ops", path, "wasm-old")
	complete(200, "ops", path)
}
