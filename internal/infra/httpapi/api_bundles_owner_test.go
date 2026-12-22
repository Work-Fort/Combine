package web

import (
	"bytes"
	"strings"
	"testing"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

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
