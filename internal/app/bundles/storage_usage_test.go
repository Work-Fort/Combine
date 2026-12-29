package bundles

import (
	"fmt"
	"slices"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// uses lists the uses of all objects as "content app kept".
func (e *env) uses(keep int, contents ...string) []string {
	e.Helper()
	names := make(map[string]string)
	for _, c := range contents {
		names[sum(c)] = c
	}
	var got []string
	if err := e.store.EachWebBundleObjectUse(e.Context(), keep, e.svc.now(), func(u domain.WebBundleObjectUse) error {
		if u.ProjectID != "prj_1" || u.Size != int64(len(names[u.SHA256])) {
			e.Errorf("use = %+v", u)
		}
		got = append(got, fmt.Sprintf("%s %s %t", names[u.SHA256], u.AppID, u.Kept))
		return nil
	}); err != nil {
		e.Fatal(err)
	}
	slices.Sort(got)
	return got
}

func TestEachWebBundleObjectUse(t *testing.T) {
	onStores(t, func(e *env) {
		contents := []string{"shared", "old-one", "new-one", "other-app", "uploading"}
		check := func(keep int, want ...string) {
			e.Helper()
			if got := e.uses(keep, contents...); !slices.Equal(got, want) {
				e.Errorf("uses with keep %d = %q, want %q", keep, got, want)
			}
		}
		check(1)

		old := e.buildOf("app_1", "job1", "shared", "old-one")
		e.buildOf("app_1", "job2", "new-one")
		e.buildOf("app_2", "job3", "shared", "other-app")
		check(1, "new-one app_1 true", "old-one app_1 false", "other-app app_2 true", "shared app_1 false", "shared app_2 true")
		check(2, "new-one app_1 true", "old-one app_1 true", "other-app app_2 true", "shared app_1 true", "shared app_2 true")

		// What the cleanup frees is what only removable builds use.
		e.keep("1")
		e.cleanup(true, int64(len("old-one")), old)

		// An upload uses what it stored, until it expires.
		req := request("job4", commitA, bundle("uploading", "never-sent"))
		req.AppId, req.GameId = "app_3", ""
		up := e.begin(req)
		e.put(up.GetUploadId(), "uploading")
		all := []string{"new-one app_1 true", "old-one app_1 true", "other-app app_2 true", "shared app_1 true", "shared app_2 true"}
		check(9, append(slices.Clone(all), "uploading app_3 true")...)
		e.advance(UploadTTL + 1)
		check(9, append(slices.Clone(all), "uploading  false")...)
		if err := e.svc.Sweep(e.Context()); err != nil {
			e.Fatal(err)
		}
		check(9, all...)
	})
}
