package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/tests/testgit"
)

func TestRevisionDownloadAuthAndSafeContentTypes(t *testing.T) {
	a := newRevisionApp(t)
	const (
		binary = "application/octet-stream"
		png    = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"
		html   = "<!DOCTYPE html><script>alert(1)</script>"
		svg    = `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`
	)
	large := strings.Repeat("0123456789abcdef", 20<<16) // 20 MiB, more than a window can reach
	files := map[string]string{
		"a.png": png, "a.jpg": "\xff\xd8\xff\xe0", "a.gif": "GIF89a..", "a.webp": "RIFF\x04\x00\x00\x00WEBPVP8 ", "a.bmp": "BM......",
		"a.html": html, "a.svg": svg, "xml.svg": "<?xml version=\"1.0\"?>" + svg, "fake.png": html, "empty": "", "large": large,
		"caf\u00e9 \"1\".txt": "x", "a\r\nSet-Cookie: b": "x",
	}
	var entries []testgit.Entry
	for name, content := range files {
		entries = append(entries, testgit.Entry{Mode: "100644", Name: name, ID: a.git.Blob(content)})
	}
	dir := a.git.Tree(entries...)
	old := a.head
	const huge = "00000000000000000000000000000000000000b1"
	a.git.CutBlob(huge, 1<<40, "")
	a.head = a.git.Commit(a.git.Tree(
		testgit.Entry{Mode: "100644", Name: "huge", ID: huge},
		testgit.Entry{Mode: "040000", Name: "img", ID: dir},
		testgit.Entry{Mode: "120000", Name: "link", ID: a.git.Blob("img/a.png")},
		testgit.Entry{Mode: "160000", Name: "sub", ID: old},
	), "files", old)
	secret := a.git.Commit(a.tree, "secret", old)
	a.git.SetRefs(map[string]string{"refs/heads/main": a.head, "refs/remotes/upstream/heads/private": secret})
	download := func(name string, more ...string) string {
		return a.url("download", a.head, append([]string{"path=" + url.QueryEscape(name)}, more...)...)
	}

	for _, tc := range []struct{ name, query, kind, disposition string }{
		{"a.png", "inline=0", binary, `attachment; filename="a.png"`},
		{"a.png", "inline=1", "image/png", "inline"},
		{"a.jpg", "inline=1", "image/jpeg", "inline"},
		{"a.gif", "inline=1", "image/gif", "inline"},
		{"a.webp", "inline=1", "image/webp", "inline"},
		{"a.bmp", "inline=1", binary, `attachment; filename="a.bmp"`},
		{"a.html", "inline=1", binary, `attachment; filename="a.html"`},
		{"a.svg", "inline=1", binary, `attachment; filename="a.svg"`},
		{"xml.svg", "inline=1", binary, `attachment; filename="xml.svg"`},
		{"fake.png", "inline=1", binary, `attachment; filename="fake.png"`},
		{"empty", "inline=1", binary, `attachment; filename="empty"`},
		{"large", "inline=0", binary, `attachment; filename="large"`},
		{"caf\u00e9 \"1\".txt", "inline=0", binary, `attachment; filename="caf_ _1_.txt"; filename*=UTF-8''caf%C3%A9%20%221%22.txt`},
		{"a\r\nSet-Cookie: b", "inline=0", binary, `attachment; filename="a__Set-Cookie: b"`},
	} {
		rec := a.get("alice", download("img/"+tc.name, tc.query))
		h := rec.Header()
		if rec.Code != http.StatusOK || rec.Body.String() != files[tc.name] {
			t.Errorf("%q: %d with %d bytes, want %d", tc.name, rec.Code, rec.Body.Len(), len(files[tc.name]))
		}
		if h.Get("Content-Type") != tc.kind || h.Get("Content-Disposition") != tc.disposition || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%q?%s: %v", tc.name, tc.query, h)
		}
	}
	if rec := a.get("alice", a.url("download", a.head, "path_bytes=aW1nL2EucG5n")); rec.Body.String() != png || rec.Header().Get("Content-Disposition") != `attachment; filename="a.png"` {
		t.Errorf("path_bytes: %d %v", rec.Code, rec.Header())
	}

	a.refused("no sign-in", "", download("img/a.png"), http.StatusUnauthorized, "unauthenticated")
	a.refused("no grant", "mallory", download("img/a.png"), http.StatusNotFound, "not_found")
	for name, commit := range map[string]string{"hidden": secret, "dangling": a.git.Commit(a.tree, "dangling"), "missing": strings.Repeat("ab", 20)} {
		a.refused(name, "alice", a.url("download", commit, "path=README.md"), http.StatusNotFound, "revision_not_found")
	}
	for _, name := range []string{"img", "link", "sub"} {
		a.refused(name, "alice", download(name), http.StatusBadRequest, "not_a_file")
	}
	a.refused("no such file", "alice", download("nope"), http.StatusNotFound, "path_not_found")
	a.refused("too large", "alice", download("huge"), http.StatusRequestEntityTooLarge, "limit_exceeded")
	for _, name := range []string{"", "/img/a.png", "img/../link", "img//a.png"} {
		a.refused("path "+name, "alice", download(name), http.StatusBadRequest, "invalid_request")
	}
	for _, q := range []string{"inline=yes", "inline=1&inline=1", "x=1"} {
		a.refused(q, "alice", download("img/a.png", q), http.StatusBadRequest, "invalid_request")
	}
	a.refused("no repo_id", "alice", strings.Replace(download("img/a.png"), "repo_id="+a.id, "", 1), http.StatusBadRequest, "invalid_request")

	a.grant("alice", "repo:write:"+revisionRepoName)
	a.refused("repo:read taken away", "alice", download("img/a.png"), http.StatusForbidden, "forbidden")
	a.grant("alice", "repo:read:"+revisionRepoName)
	pinned := download("img/a.png")
	a.recreate()
	a.refused("the ID of an earlier repository", "alice", pinned, http.StatusNotFound, "not_found")
	a.reader.during = a.recreate
	a.refused("replaced during the call", "alice", download("img/a.png"), http.StatusNotFound, "not_found")
}

// Over a real connection, a file that Git can't read to its end must not look complete, and
// the connection still works after a download.
func TestRevisionDownloadCutShort(t *testing.T) {
	a := newRevisionApp(t)
	const cut = "00000000000000000000000000000000000000b1"
	a.git.CutBlob(cut, 2<<20, strings.Repeat("x", 1<<10))
	a.head = a.git.Commit(a.git.Tree(testgit.Entry{Mode: "100644", Name: "cut", ID: cut}, testgit.Entry{Mode: "100644", Name: "ok", ID: a.git.Blob("ok")}), "cut")
	a.git.SetRefs(map[string]string{"refs/heads/main": a.head})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := policy.WithProviderContext(a.ctx, policy.NewProvider(a.st, nil, policy.Bootstrap{}))
		a.routes.ServeHTTP(w, r.WithContext(ctx))
	}))
	defer srv.Close()
	get := func(name string) (status int, length int64, body []byte, err error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+a.url("download", a.head, "path="+name), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer alice")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck // only read
		body, err = io.ReadAll(resp.Body)
		return resp.StatusCode, resp.ContentLength, body, err
	}
	for range 2 {
		if _, length, body, err := get("ok"); err != nil || string(body) != "ok" || length != 2 {
			t.Errorf("ok: %q (%v), length %d", body, err, length)
		}
	}
	if status, _, body, err := get("cut"); status == http.StatusOK && err == nil {
		t.Errorf("a cut file looks complete with %d bytes", len(body))
	}
}
