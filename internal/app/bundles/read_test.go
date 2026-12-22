package bundles

import (
	"errors"
	"io"
	"os"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/proto"
)

func (e *env) upload(project, app, job string, m *combinev1.WebBundleManifest, contents ...string) string {
	e.Helper()
	up := e.begin(&combinev1.BeginWebBundleUploadRequest{ProjectId: project, AppId: app, JobId: job, SourceSha: commitA, Manifest: m})
	e.put(up.GetUploadId(), contents...)
	receipt := e.complete(up.GetUploadId())
	if receipt.GetAppId() != app || receipt.GetGameId() != app {
		e.Errorf("receipt = %v, want app %s in both fields", receipt, app)
	}
	return receipt.GetDigest()
}

func TestReadNeedsReceipt(t *testing.T) {
	onStores(t, func(e *env) {
		m := bundle("page", "wasm")
		m.Files[1].Path = "dir/a%2e b.wasm"
		m.Files[1].MediaType = "application/wasm"
		digest := e.upload("prj_1", "app_1", "job1", m, "page", "wasm")
		// The same file, but in another build, app and project.
		second := e.upload("prj_1", "app_2", "job2", bundle("page", "more"), "page", "more")
		foreign := e.upload("prj_2", "app_1", "job3", bundle("page", "secret"), "page", "secret")
		// Everything is stored, but nothing vouches for it yet.
		open := bundle("page", "wasm", "more")
		e.begin(request("job4", commitA, open))

		got, err := e.svc.Manifest(t.Context(), "prj_1", "app_1", digest)
		if err != nil || !proto.Equal(got, m) {
			t.Errorf("manifest = %v, %v", got, err)
		}
		f, err := e.svc.OpenFile(t.Context(), "prj_1", "app_1", digest, "dir/a%2e b.wasm")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if b, err := io.ReadAll(f); err != nil || string(b) != "wasm" || f.SHA256 != sum("wasm") || f.MediaType != "application/wasm" {
			t.Errorf("file = %q, %v, %s, %s", b, err, f.SHA256, f.MediaType)
		}

		for _, c := range [][4]string{
			{"prj_1", "app_1", second, "f0"},
			{"prj_1", "app_2", digest, "f0"},
			{"prj_1", "app_1", foreign, "f0"},
			{"prj_2", "app_1", digest, "f0"},
			{"prj_1", "game_1", Digest(open), "f0"},
			{"prj_1", "app_1", sum("page"), "f0"},
			{"prj_1", "", digest, "f0"},
			{"..", "app_1", digest, "f0"},
		} {
			_, err := e.svc.Manifest(t.Context(), c[0], c[1], c[2])
			wantCode(t, err, CodeNotFound)
			_, err = e.svc.OpenFile(t.Context(), c[0], c[1], c[2], c[3])
			wantCode(t, err, CodeNotFound)
		}
		for _, p := range []string{"", "f1", "F0", "/f0", "./f0", "dir", "dir/", "dir/../f0", "../../prj_2/f1", "dir/a. b.wasm", sum("page")} {
			_, err := e.svc.OpenFile(t.Context(), "prj_1", "app_1", digest, p)
			wantCode(t, err, CodeNotFound)
		}

		// A damaged file is a server error, not an unknown one.
		if err := os.WriteFile(e.svc.objectPath("prj_1", sum("page")), []byte("pag"), 0o600); err != nil {
			t.Fatal(err)
		}
		var refused *Error
		if _, err := e.svc.OpenFile(t.Context(), "prj_1", "app_1", digest, "f0"); err == nil || errors.As(err, &refused) {
			t.Errorf("damaged file = %v", err)
		}
	})
}

func TestCheckTargetAppID(t *testing.T) {
	for _, c := range []struct{ app, game, want string }{
		{"a", "", "a"}, {"", "a", "a"}, {"a", "a", "a"}, {"a", "b", ""}, {"", "", ""}, {"../x", "", ""},
	} {
		req := request("job", commitA, bundle("page"))
		req.AppId, req.GameId = c.app, c.game
		project, app, err := CheckTarget(req)
		if c.want == "" {
			wantCode(t, err, CodeInvalidRequest)
		} else if err != nil || project != "prj_1" || app != c.want {
			t.Errorf("app_id %q, game_id %q = %q, %q, %v", c.app, c.game, project, app, err)
		}
	}
}

// The rule is the same for every request that names an app.
func TestCheckAppID(t *testing.T) {
	for name, build := range map[string]func(app, old string) appRef{
		"begin":          func(a, o string) appRef { return &combinev1.BeginWebBundleUploadRequest{AppId: a, GameId: o} },
		"promotion":      func(a, o string) appRef { return &combinev1.WebBundleReleaseTarget{AppId: a, GameId: o} },
		"get visibility": func(a, o string) appRef { return &combinev1.GetWebBundleVisibilityRequest{AppId: a, GameId: o} },
		"set visibility": func(a, o string) appRef { return &combinev1.SetWebBundleVisibilityRequest{AppId: a, GameId: o} },
		"builds":         func(a, o string) appRef { return &combinev1.ListWebBundleBuildsRequest{AppId: a, GameId: o} },
	} {
		for _, c := range []struct{ app, old, want string }{
			{"a", "", "a"}, {"", "a", "a"}, {"a", "a", "a"}, {"a", "b", ""}, {"", "", ""}, {"", "../x", ""},
		} {
			app, err := checkAppID(build(c.app, c.old))
			if c.want == "" {
				wantCode(t, err, CodeInvalidRequest)
			} else if err != nil || app != c.want {
				t.Errorf("%s: app_id %q, game_id %q = %q, %v", name, c.app, c.old, app, err)
			}
		}
	}
}
