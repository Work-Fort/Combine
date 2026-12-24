package web

import (
	"encoding/json"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/domain"
)

// The answer of api_bundles_cleanup.go before it had a Proto type.

type bundleCleanupResponse struct {
	DryRun         bool                    `json:"dry_run"`
	KeepUnpromoted int                     `json:"keep_unpromoted"`
	FreedBytes     int64                   `json:"freed_bytes"`
	Removed        []removedBundleResponse `json:"removed"`
}

type removedBundleResponse struct {
	ProjectID  string    `json:"project_id"`
	AppID      string    `json:"app_id"`
	Digest     string    `json:"digest"`
	UploadedAt time.Time `json:"uploaded_at"`
	// FreedBytes leaves out files that something else still uses.
	FreedBytes int64 `json:"freed_bytes"`
}

func TestBundleCleanupAnswerStaysPlain(t *testing.T) {
	samePlain(t, bundleCleanupResponse{Removed: []removedBundleResponse{}}, bundleCleanupToProto(&bundles.Cleanup{}))
	build := filled[domain.WebBundleBuild]()
	samePlain(t, bundleCleanupResponse{
		DryRun: true, KeepUnpromoted: 3,
		Removed: []removedBundleResponse{{ProjectID: build.ProjectID, AppID: build.AppID, Digest: build.Digest, UploadedAt: build.UploadedAt}},
	}, bundleCleanupToProto(&bundles.Cleanup{DryRun: true, Keep: 3, Removed: []bundles.RemovedBuild{{WebBundleBuild: build}}}))
	samePlain(t, bundleCleanupResponse{FreedBytes: 1 << 60, Removed: []removedBundleResponse{{FreedBytes: 1 << 60}}},
		&combinev1.CleanUpWebBundlesResponse{FreedBytes: 1 << 60, Removed: []*combinev1.RemovedWebBundle{{FreedBytes: 1 << 60, UploadedAt: timestamppb.New(time.Time{})}}})
}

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
