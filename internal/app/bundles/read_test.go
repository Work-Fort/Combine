package bundles

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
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

// uploadUnchecked stores a build of prj_1 with the given cover, without the checks
// of an upload on it.
func (e *env) uploadUnchecked(app, cover string, m *combinev1.WebBundleManifest, contents ...string) string {
	e.Helper()
	// Without a cover, the upload stores the files.
	e.upload("prj_1", app, "files", m, contents...)
	m.Launch.Cover = cover
	b, err := wire.Marshal(m)
	if err != nil {
		e.Fatal(err)
	}
	var files []domain.WebBundleContent
	for _, c := range contents {
		files = append(files, domain.WebBundleContent{SHA256: sum(c), Size: int64(len(c))})
	}
	digest := Digest(m)
	if err := e.store.CreateWebBundle(e.Context(), &domain.WebBundle{ProjectID: "prj_1", Digest: digest, Manifest: string(b), CreatedAt: e.clock}, files); err != nil {
		e.Fatal(err)
	}
	if err := e.store.CreateWebBundleReceipt(e.Context(), &domain.WebBundleReceipt{
		WebBundleJob: domain.WebBundleJob{ProjectID: "prj_1", GameID: app, JobID: "cover"},
		UploadID:     "upload-" + app, SourceSHA: commitA, Digest: digest, UploadedAt: e.clock,
	}); err != nil {
		e.Fatal(err)
	}
	return digest
}

func TestOpenCover(t *testing.T) {
	const (
		jpeg = "\xff\xd8\xff\xe0-cover"
		webp = "RIFF\x10\x00\x00\x00WEBPVP8 -cover"
		svg  = `<svg xmlns="http://www.w3.org/2000/svg"/>`
	)
	onStores(t, func(e *env) {
		job := 0
		// upload stores a build whose file f1 has the name, content and type.
		upload := func(app, name, content, mediaType, cover string) string {
			t.Helper()
			job++
			m := bundle("page", content)
			m.Files[1].Path, m.Files[1].MediaType, m.Launch.Cover = name, mediaType, cover
			return e.upload("prj_1", app, fmt.Sprintf("cover%d", job), m, "page", content)
		}
		for _, c := range []struct{ name, content, mediaType string }{
			{"cover.png", png, "image/png"},
			{"cover.svg", jpeg, "image/jpeg"}, // The name does not count.
			{"cover", webp, "image/webp"},
		} {
			digest := upload("app_1", c.name, c.content, c.mediaType, c.name)
			f, err := e.svc.OpenCover(t.Context(), "prj_1", "app_1", digest)
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
				continue
			}
			if b, err := io.ReadAll(f); err != nil || string(b) != c.content || f.MediaType != c.mediaType || f.SHA256 != sum(c.content) {
				t.Errorf("%s = %q, %v, %s, %s", c.name, b, err, f.MediaType, f.SHA256)
			}
			_ = f.Close()
		}

		missing := func(project, app, digest string) {
			t.Helper()
			_, err := e.svc.OpenCover(t.Context(), project, app, digest)
			wantCode(t, err, CodeNotFound)
		}
		digest := upload("app_1", "c.png", png, "image/png", "c.png")
		other := upload("app_2", "d.png", png, "image/png", "d.png")
		missing("prj_1", "app_1", other)
		missing("prj_1", "app_2", digest)
		missing("prj_2", "app_1", digest)
		missing("prj_1", "app_1", sum("x"))
		// An image that is not named as the cover is none.
		missing("prj_1", "app_1", upload("app_1", "cover.png", png, "image/png", ""))
		// An image that claims to be something that a browser would run.
		for _, mediaType := range []string{"image/svg+xml", "text/html", "image/jpeg"} {
			// Complete refuses these now, but older builds may have them.
			app := "old_" + strings.NewReplacer("/", "_", "+", "_").Replace(mediaType)
			m := bundle("page", png)
			m.Files[1].MediaType = mediaType
			missing("prj_1", app, e.uploadUnchecked(app, "f1", m, "page", png))
		}

		// Upload refuses other content already, but reading does not rely on it.
		replaced := png + strings.Repeat(" ", len(svg)-len(png))
		digest = upload("app_1", "cover.png", replaced, "image/png", "cover.png")
		if err := os.WriteFile(e.svc.objectPath("prj_1", sum(replaced)), []byte(svg), 0o600); err != nil {
			t.Fatal(err)
		}
		missing("prj_1", "app_1", digest)
	})
}

func TestOpenCoverSizeLimit(t *testing.T) {
	onStores(t, func(e *env) {
		for _, c := range []struct {
			size int
			ok   bool
		}{{MaxCoverSize, true}, {MaxCoverSize + 1, false}} {
			content := png + strings.Repeat("x", c.size-len(png))
			m := bundle("page", content)
			m.Files[1].MediaType = "image/png"
			app := fmt.Sprintf("app_%d", c.size)
			// Begin refuses larger covers, so store the build without that check.
			digest := e.uploadUnchecked(app, "f1", m, "page", content)
			f, err := e.svc.OpenCover(t.Context(), "prj_1", app, digest)
			if !c.ok {
				wantCode(t, err, CodeNotFound)
			} else if err != nil {
				t.Errorf("cover of %d bytes: %v", c.size, err)
			} else {
				_ = f.Close()
			}
		}
	})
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
