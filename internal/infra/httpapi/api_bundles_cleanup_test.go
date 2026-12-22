package web

import (
	"encoding/json"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
)

func TestBundleCleanupAPI(t *testing.T) {
	call := newPolicyAPI(t, []string{"root"})
	expect := func(want int, user, method, path, body string) string {
		t.Helper()
		got, resp := call(user, method, path, body)
		if got != want {
			t.Fatalf("%s %s %s = %d, want %d: %s", user, method, path, got, want, resp)
		}
		return resp
	}
	expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "bundle:*", "principals": ["bot"], "capabilities": ["bundle:upload", "bundle:promote", "bundle:read"]},
		{"repo": "*", "principals": ["ops"], "capabilities": ["policy:read", "policy:onboard", "repo:admin"]}
	]}`)
	expect(200, "root", "PUT", "/settings/web_bundle_keep_unpromoted", `{"value":"1"}`)
	expect(400, "root", "PUT", "/settings/web_bundle_keep_unpromoted", `{"value":"0"}`)

	for job, content := range map[string]string{"job1": "page1", "job2": "page2"} {
		var up combinev1.BeginWebBundleUploadResponse
		resp := expect(200, "bot", "POST", "/bundles/uploads", mustWire(t, bundleRequest("prj_1", "app_1", job, content)))
		if err := wire.Unmarshal([]byte(resp), &up); err != nil {
			t.Fatal(err)
		}
		path := "/bundles/uploads/" + up.GetUploadId()
		expect(200, "bot", "PUT", path+"/files/"+bundleSum(content), content)
		expect(200, "bot", "POST", path+"/complete", "")
	}

	const cleanup = "/bundles/cleanup"
	for _, user := range []string{"bot", "ops", "scoped"} {
		expect(403, user, "GET", cleanup, "")
		expect(403, user, "POST", cleanup, "")
	}
	for _, c := range []struct {
		method string
		dryRun bool
		count  int
	}{{"GET", true, 1}, {"GET", true, 1}, {"POST", false, 1}, {"POST", false, 0}} {
		var got bundleCleanupResponse
		if err := json.Unmarshal([]byte(expect(200, "root", c.method, cleanup, "")), &got); err != nil {
			t.Fatal(err)
		}
		if got.DryRun != c.dryRun || got.KeepUnpromoted != 1 || got.Removed == nil || len(got.Removed) != c.count || got.FreedBytes != int64(5*c.count) {
			t.Errorf("%s = %+v, want %d removed", c.method, got, c.count)
		}
		for _, b := range got.Removed {
			if b.ProjectID != "prj_1" || b.AppID != "app_1" || len(b.Digest) != 64 || b.UploadedAt.IsZero() || b.FreedBytes != 5 {
				t.Errorf("removed = %+v", b)
			}
		}
	}
}
