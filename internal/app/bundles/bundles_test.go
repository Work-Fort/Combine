package bundles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/infra/bundlefiles"
)

const (
	commitA = "0123456789abcdef0123456789abcdef01234567"
	commitB = "89abcdef0123456789abcdef0123456789abcdef"
	png     = "\x89PNG\r\n\x1a\n-cover"
)

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

type env struct {
	*testing.T
	svc   *Service
	disk  bundlefiles.Dir
	store domain.Store
	logs  *bytes.Buffer
	mu    sync.Mutex
	clock time.Time
}

// onStores runs fn on SQLite and, if COMBINE_TEST_POSTGRES_DSN names a
// disposable database, on PostgreSQL.
func onStores(t *testing.T, fn func(e *env)) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			dsn := filepath.Join(t.TempDir(), "combine.db")
			if driver == "postgres" {
				if dsn = os.Getenv("COMBINE_TEST_POSTGRES_DSN"); dsn == "" {
					t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
				}
			}
			st, err := infra.Open(dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			logs := &bytes.Buffer{}
			logger := log.NewWithOptions(logs, log.Options{Formatter: log.JSONFormatter})
			e := &env{T: t, store: st, logs: logs, clock: time.Now()}
			e.disk = bundlefiles.Dir(filepath.Join(t.TempDir(), "bundles"))
			e.svc = New(st, settings.New(st, nil, logger), e.disk, logger)
			e.svc.now = func() time.Time {
				e.mu.Lock()
				defer e.mu.Unlock()
				return e.clock
			}
			if driver == "postgres" {
				resetPostgres(t, dsn)
			}
			fn(e)
		})
	}
}

func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clock = e.clock.Add(d)
}

func (e *env) budget(v string) {
	e.Helper()
	if err := e.svc.settings.Set(e.Context(), domain.SettingActor{}, map[string]string{domain.SettingWebBundleBudget: v}); err != nil {
		e.Fatal(err)
	}
}

func (e *env) usage(want int) {
	e.Helper()
	if n, err := e.svc.Usage(e.Context()); err != nil || n != int64(want) {
		e.Errorf("usage = %d, %v; want %d", n, err, want)
	}
}

// files returns how many files the service keeps on disk.
func (e *env) files(want int) {
	e.Helper()
	n := 0
	err := filepath.WalkDir(string(e.disk), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) || n != want {
		e.Errorf("%d files on disk, %v; want %d", n, err, want)
	}
}

// logged checks that one log line contains all parts.
func (e *env) logged(parts ...string) {
	e.Helper()
	for line := range strings.Lines(e.logs.String()) {
		if !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(line, p) }) {
			return
		}
	}
	e.Errorf("no log line has %q: %s", parts, e.logs)
}

func wantCode(t testing.TB, err error, code string) {
	t.Helper()
	var refused *Error
	if !errors.As(err, &refused) || refused.Code != code {
		t.Errorf("error = %v, want code %s", err, code)
	}
}

// bundle describes a bundle whose files have the given contents. The first is
// the page to open.
func bundle(contents ...string) *combinev1.WebBundleManifest {
	m := &combinev1.WebBundleManifest{Launch: &combinev1.WebBundleLaunch{EntryPoint: "f0", Title: "App"}}
	for i, c := range contents {
		m.Files = append(m.Files, &combinev1.WebBundleFile{Path: fmt.Sprintf("f%d", i), Sha256: sum(c), Size: int64(len(c)), MediaType: "text/plain"})
	}
	return m
}

func request(job, commit string, m *combinev1.WebBundleManifest) *combinev1.BeginWebBundleUploadRequest {
	return &combinev1.BeginWebBundleUploadRequest{ProjectId: "prj_1", GameId: "app_1", JobId: job, SourceSha: commit, Manifest: m}
}

func (e *env) begin(req *combinev1.BeginWebBundleUploadRequest) *combinev1.BeginWebBundleUploadResponse {
	e.Helper()
	resp, err := e.svc.Begin(e.Context(), "sub-bot", req)
	if err != nil {
		e.Fatalf("begin: %v", err)
	}
	return resp
}

func (e *env) put(upload string, contents ...string) {
	e.Helper()
	for _, c := range contents {
		resp, err := e.svc.StoreFile(e.Context(), upload, sum(c), int64(len(c)), strings.NewReader(c))
		if err != nil || resp.GetSha256() != sum(c) || resp.GetSize() != int64(len(c)) {
			e.Fatalf("store %q = %v, %v", c, resp, err)
		}
	}
}

func (e *env) complete(upload string) *combinev1.WebBundleReceipt {
	e.Helper()
	receipt, err := e.svc.Complete(e.Context(), upload)
	if err != nil {
		e.Fatalf("complete: %v", err)
	}
	return receipt
}

func (e *env) missing(resp *combinev1.BeginWebBundleUploadResponse, contents ...string) {
	e.Helper()
	want := []string{}
	for _, c := range contents {
		want = append(want, sum(c))
	}
	slices.Sort(want)
	if !slices.Equal(resp.GetMissingSha256(), want) {
		e.Errorf("missing = %v, want %v", resp.GetMissingSha256(), want)
	}
}

func TestUploadAndReceipts(t *testing.T) {
	onStores(t, func(e *env) {
		m := bundle("page", "wasm", "", "page")
		up := e.begin(request("job1", commitA, m))
		e.missing(up, "page", "wasm", "")
		if up.GetReceipt() != nil || up.GetUploadId() == "" || !up.GetExpiresAt().AsTime().After(e.svc.now()) {
			t.Errorf("begin = %v", up)
		}
		e.usage(8)

		// Nothing is accepted before every file is there.
		_, err := e.svc.Complete(e.Context(), up.GetUploadId())
		wantCode(t, err, CodeMissingFiles)
		e.put(up.GetUploadId(), "page", "")
		e.put(up.GetUploadId(), "page") // again
		e.usage(8)
		_, err = e.svc.Complete(e.Context(), up.GetUploadId())
		wantCode(t, err, CodeMissingFiles)

		// The same request resumes.
		again := e.begin(request("job1", commitA, m))
		if again.GetUploadId() != up.GetUploadId() {
			t.Errorf("resumed as %s, want %s", again.GetUploadId(), up.GetUploadId())
		}
		e.missing(again, "wasm")
		e.put(up.GetUploadId(), "wasm")
		first := e.complete(up.GetUploadId())
		if first.GetProjectId() != "prj_1" || first.GetAppId() != "app_1" || first.GetGameId() != "" || first.GetJobId() != "job1" || first.GetSourceSha() != commitA ||
			first.GetDigest() != Digest(m) || first.GetUploadedAt().AsTime().IsZero() {
			t.Errorf("receipt = %v", first)
		}
		if got, err := os.ReadFile(e.disk.ObjectPath("prj_1", sum("wasm"))); err != nil || string(got) != "wasm" {
			t.Errorf("stored %q, %v", got, err)
		}

		// Retries of the job get the same receipt, however late.
		e.advance(48 * time.Hour)
		if got := e.complete(up.GetUploadId()); !proto.Equal(got, first) {
			t.Errorf("repeated complete = %v, want %v", got, first)
		}
		if got := e.begin(request("job1", commitA, m)); !proto.Equal(got.GetReceipt(), first) || got.GetUploadId() != "" || len(got.GetMissingSha256()) != 0 {
			t.Errorf("repeated begin = %v", got)
		}

		// Other jobs and commits share the files but get their own receipts.
		for _, c := range [][2]string{{"job2", commitA}, {"job3", commitB}} {
			up := e.begin(request(c[0], c[1], m))
			e.missing(up)
			got := e.complete(up.GetUploadId())
			if got.GetDigest() != first.GetDigest() || got.GetJobId() != c[0] || got.GetSourceSha() != c[1] {
				t.Errorf("receipt = %v", got)
			}
		}
		e.usage(8)
		e.files(3)

		// Another app of the project too, but another project never learns
		// what this one stores.
		second := request("job1", commitA, m)
		second.GameId = "app_2"
		e.missing(e.begin(second))
		other := request("job1", commitA, m)
		other.ProjectId = "prj_2"
		e.missing(e.begin(other), "page", "wasm", "")
		e.usage(16)

		// The job is done, so it cannot change its mind.
		_, err = e.svc.Begin(e.Context(), "sub-bot", request("job1", commitA, bundle("other")))
		wantCode(t, err, CodeJobConflict)
		_, err = e.svc.Begin(e.Context(), "sub-bot", request("job1", commitB, m))
		wantCode(t, err, CodeJobConflict)
	})
}

func TestStoreFileChecksContent(t *testing.T) {
	onStores(t, func(e *env) {
		up := e.begin(request("job", commitA, bundle("right content"))).GetUploadId()
		sha := sum("right content")
		for name, c := range map[string]struct {
			length int64
			body   io.Reader
		}{
			"wrong content":   {13, strings.NewReader("wrong content")},
			"announced short": {5, strings.NewReader("right")},
			"short":           {-1, strings.NewReader("right")},
			"long":            {-1, strings.NewReader("right content and more")},
			"cut off":         {13, io.MultiReader(strings.NewReader("right"), iotest.ErrReader(io.ErrUnexpectedEOF))},
		} {
			_, err := e.svc.StoreFile(e.Context(), up, sha, c.length, c.body)
			if wantCode(t, err, CodeHashMismatch); t.Failed() {
				t.Fatal(name)
			}
			e.files(0)
		}
		e.missing(e.begin(request("job", commitA, bundle("right content"))), "right content")

		_, err := e.svc.StoreFile(e.Context(), up, sum("x"), 1, strings.NewReader("x"))
		wantCode(t, err, CodeUnknownFile)
		_, err = e.svc.StoreFile(e.Context(), "upl_x", sha, 13, strings.NewReader("right content"))
		wantCode(t, err, CodeUploadNotFound)
		_, err = e.svc.Complete(e.Context(), "upl_x")
		wantCode(t, err, CodeUploadNotFound)
		e.put(up, "right content")
	})
}

// A file goes to disk while it arrives, and a second request for it waits.
func TestStoreFileStreams(t *testing.T) {
	onStores(t, func(e *env) {
		content := strings.Repeat("0123456789abcdef", 1<<16) // 1 MiB
		up := e.begin(request("job", commitA, bundle(content))).GetUploadId()
		r, w := io.Pipe()
		errs := make(chan error, 2)
		go func() {
			_, err := e.svc.StoreFile(context.Background(), up, sum(content), -1, r)
			errs <- err
		}()
		half := len(content) / 2
		if _, err := io.WriteString(w, content[:half]); err != nil {
			t.Fatal(err)
		}
		temps, err := filepath.Glob(filepath.Join(e.disk.IncompleteDir(), "*"))
		if err != nil || len(temps) != 1 {
			t.Fatalf("temporary files = %v, %v", temps, err)
		}
		// The pipe hands over a write once it was read; the last chunk may
		// still be on its way to the file.
		if info, err := os.Stat(temps[0]); err != nil || info.Size() < int64(half-64<<10) {
			t.Errorf("after %d bytes the file is %v, %v", half, info, err)
		}

		ctx, cancel := context.WithTimeout(e.Context(), 50*time.Millisecond)
		defer cancel()
		if _, err := e.svc.StoreFile(ctx, up, sum(content), -1, strings.NewReader(content)); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("second transfer of the file = %v, want it to wait", err)
		}
		go func() {
			_, err := e.svc.StoreFile(context.Background(), up, sum(content), -1, strings.NewReader(content))
			errs <- err
		}()
		if _, err := io.WriteString(w, content[half:]); err != nil {
			t.Fatal(err)
		}
		w.Close()
		for range 2 {
			if err := <-errs; err != nil {
				t.Error(err)
			}
		}
		e.files(1)
	})
}

func TestBudget(t *testing.T) {
	onStores(t, func(e *env) {
		e.budget("10")
		first := e.begin(request("job1", commitA, bundle("123456"))) // reserves 6
		_, err := e.svc.Begin(e.Context(), "sub-bot", request("job2", commitA, bundle("abcde")))
		wantCode(t, err, CodeOverBudget)
		e.usage(6)
		e.put(first.GetUploadId(), "123456")
		e.complete(first.GetUploadId())

		_, err = e.svc.Begin(e.Context(), "sub-bot", request("job2", commitA, bundle("abcde")))
		wantCode(t, err, CodeOverBudget)
		second := e.begin(request("job2", commitA, bundle("abcd"))) // exactly full

		// A replacement that does not fit leaves the unfinished upload alone.
		_, err = e.svc.Begin(e.Context(), "sub-bot", request("job2", commitA, bundle("abcde")))
		wantCode(t, err, CodeOverBudget)
		e.put(second.GetUploadId(), "abcd")

		// Files that are stored need no room, even over a lowered budget.
		e.budget("0")
		e.complete(e.begin(request("job3", commitB, bundle("123456"))).GetUploadId())
		e.complete(second.GetUploadId())
		_, err = e.svc.Begin(e.Context(), "sub-bot", request("job4", commitA, bundle("x")))
		wantCode(t, err, CodeOverBudget)
		e.usage(10)
		e.files(2)
	})
}

// Uploads that begin at once cannot reserve more than the budget together.
func TestBudgetConcurrent(t *testing.T) {
	onStores(t, func(e *env) {
		e.budget("50")
		var wg sync.WaitGroup
		results := make(chan error, 20)
		for i := range 20 {
			wg.Go(func() {
				content := fmt.Sprintf("content %02d", i) // 10 bytes
				_, err := e.svc.Begin(context.Background(), "sub-bot", request(fmt.Sprint("job", i), commitA, bundle(content)))
				results <- err
			})
		}
		wg.Wait()
		close(results)
		accepted := 0
		for err := range results {
			if err == nil {
				accepted++
				continue
			}
			wantCode(t, err, CodeOverBudget)
		}
		if accepted != 5 {
			t.Errorf("%d uploads accepted, want 5", accepted)
		}
		e.usage(50)
	})
}

func TestAbandonedUploads(t *testing.T) {
	onStores(t, func(e *env) {
		kept := e.begin(request("job1", commitA, bundle("shared", "kept")))
		e.put(kept.GetUploadId(), "shared", "kept")
		e.complete(kept.GetUploadId())

		dead := e.begin(request("job2", commitA, bundle("shared", "sent", "never sent"))).GetUploadId()
		e.put(dead, "sent")
		e.usage(10 + 4 + 10)
		e.files(3)
		// A crashed transfer.
		temp := filepath.Join(e.disk.IncompleteDir(), "crashed")
		if err := os.WriteFile(temp, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Each file keeps the upload alive.
		e.advance(UploadTTL - time.Minute)
		e.put(dead, "sent")
		active := e.begin(request("job3", commitA, bundle("active"))).GetUploadId()
		e.put(active, "active")
		if err := e.svc.Sweep(e.Context()); err != nil {
			t.Fatal(err)
		}
		e.usage(10 + 4 + 10 + 6)

		e.advance(2 * time.Minute)
		_, err := e.svc.Complete(e.Context(), dead)
		wantCode(t, err, CodeUploadNotFound)
		if err := e.svc.Sweep(e.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.StoreFile(e.Context(), dead, sum("never sent"), -1, strings.NewReader("never sent")); err == nil {
			t.Error("stored a file of an expired upload")
		}
		e.logged("dropped an abandoned web bundle upload", `"app":"app_1"`)
		e.usage(10 + 6)
		e.files(3)
		e.complete(active)
		// The bundle is untouched.
		e.missing(e.begin(request("job4", commitB, bundle("shared", "kept"))))
	})
}

func TestReplaceUnfinishedUpload(t *testing.T) {
	onStores(t, func(e *env) {
		e.budget("12")
		old := e.begin(request("job", commitA, bundle("common", "old", "xyz"))).GetUploadId()
		e.put(old, "common", "old")
		e.usage(12)

		next := e.begin(request("job", commitA, bundle("common", "newer")))
		e.missing(next, "newer")
		e.logged("replaced an unfinished web bundle upload", `"app":"app_1"`)
		e.usage(11)
		e.files(1)
		_, err := e.svc.StoreFile(e.Context(), old, sum("xyz"), 3, strings.NewReader("xyz"))
		wantCode(t, err, CodeUploadNotFound)
		_, err = e.svc.Complete(e.Context(), old)
		wantCode(t, err, CodeUploadNotFound)

		// Another commit is different content too.
		last := e.begin(request("job", commitB, bundle("common", "newer")))
		if last.GetUploadId() == next.GetUploadId() {
			t.Error("the upload kept its ID for another commit")
		}
		e.put(last.GetUploadId(), "newer")
		if r := e.complete(last.GetUploadId()); r.GetSourceSha() != commitB {
			t.Errorf("receipt = %v", r)
		}
	})
}

// An upload dropped while a file of it arrives keeps nothing.
func TestReplacedDuringTransfer(t *testing.T) {
	onStores(t, func(e *env) {
		up := e.begin(request("job", commitA, bundle("0123456789"))).GetUploadId()
		body := io.MultiReader(strings.NewReader("01234"), readerFunc(func([]byte) (int, error) {
			e.begin(request("job", commitB, bundle("z")))
			return 0, io.EOF
		}), strings.NewReader("56789"))
		_, err := e.svc.StoreFile(e.Context(), up, sum("0123456789"), 10, body)
		wantCode(t, err, CodeUploadNotFound)
		e.usage(1)
		e.files(0)
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// A stored file that is gone from disk is noticed, and sent again.
func TestLostFile(t *testing.T) {
	onStores(t, func(e *env) {
		up := e.begin(request("job", commitA, bundle("content"))).GetUploadId()
		e.put(up, "content")
		if err := os.Remove(e.disk.ObjectPath("prj_1", sum("content"))); err != nil {
			t.Fatal(err)
		}
		_, err := e.svc.Complete(e.Context(), up)
		wantCode(t, err, CodeMissingFiles)
		e.missing(e.begin(request("job", commitA, bundle("content"))), "content")
		e.put(up, "content")
		e.complete(up)
		e.usage(7)
	})
}

func TestCoverContent(t *testing.T) {
	onStores(t, func(e *env) {
		for i, c := range []struct {
			content, mediaType string
			code               string // Empty if the upload completes.
		}{
			{png, "image/png", ""},
			{"\xff\xd8\xff\xe0 jpeg", "image/jpeg", ""},
			{"RIFF\x00\x00\x00\x00WEBPVP8 ", "image/webp", ""},
			{png, "image/jpeg", CodeInvalidBundle},
			{png, "image/svg+xml", CodeInvalidBundle},
			{png, "text/html", CodeInvalidBundle},
			{"<svg xmlns='http://www.w3.org/2000/svg'/>", "image/png", CodeInvalidCover},
			{"<svg xmlns='http://www.w3.org/2000/svg'/>", "image/svg+xml", CodeInvalidCover},
			{"GIF89a", "image/png", CodeInvalidCover},
			{"", "image/png", CodeInvalidCover},
		} {
			m := bundle("page", c.content)
			// The name does not count.
			m.Files[1].Path, m.Files[1].MediaType, m.Launch.Cover = "cover.png", c.mediaType, "cover.png"
			up := e.begin(request(fmt.Sprint("job", i), commitA, m)).GetUploadId()
			e.put(up, "page", c.content)
			_, err := e.svc.Complete(e.Context(), up)
			if c.code != "" {
				wantCode(t, err, c.code)
			} else if err != nil {
				t.Errorf("cover %q as %s: %v", c.content, c.mediaType, err)
			}
			if c.code == CodeInvalidBundle {
				for _, part := range []string{`"cover.png"`, strconv.Quote(c.mediaType), `"image/png"`} {
					if !strings.Contains(fmt.Sprint(err), part) {
						t.Errorf("cover as %s: %v does not name %s", c.mediaType, err, part)
					}
				}
			}
		}

		// The type of an image that is not the cover is not checked.
		m := bundle("page", png)
		m.Files[1].MediaType = "text/html"
		up := e.begin(request("no-cover", commitA, m)).GetUploadId()
		e.put(up, "page", png)
		e.complete(up)
	})
}

func TestCheckManifest(t *testing.T) {
	change := func(f func(m *combinev1.WebBundleManifest)) *combinev1.WebBundleManifest {
		m := bundle("page", "wasm")
		f(m)
		return m
	}
	path := func(p string) *combinev1.WebBundleManifest {
		return change(func(m *combinev1.WebBundleManifest) { m.Files[1].Path = p })
	}
	for _, p := range []string{"a", "a/b.c", "%2e%2e/x", "...", "A", "é", "a b", strings.Repeat("a", 1024)} {
		if _, err := checkManifest(path(p)); err != nil {
			t.Errorf("path %q: %v", p, err)
		}
	}
	for _, p := range []string{"", "/a", "a/", "a//b", ".", "..", "a/../b", "./a", `a\b`, "a\x00", "a\nb", "a\x7f", "e\u0301", "\xff", "f0", strings.Repeat("a", 1025)} {
		_, err := checkManifest(path(p))
		if wantCode(t, err, CodeInvalidBundle); t.Failed() {
			t.Fatalf("path %q", p)
		}
	}
	for name, c := range map[string]struct {
		code string
		f    func(m *combinev1.WebBundleManifest)
	}{
		"upper-case hash":       {CodeInvalidBundle, func(m *combinev1.WebBundleManifest) { m.Files[1].Sha256 = strings.ToUpper(m.Files[1].Sha256) }},
		"negative size":         {CodeInvalidBundle, func(m *combinev1.WebBundleManifest) { m.Files[1].Size = -1 }},
		"two sizes":             {CodeInvalidBundle, func(m *combinev1.WebBundleManifest) { m.Files[1].Sha256 = m.Files[0].Sha256; m.Files[1].Size = 9 }},
		"no media type":         {CodeInvalidBundle, func(m *combinev1.WebBundleManifest) { m.Files[1].MediaType = "" }},
		"media type line break": {CodeInvalidBundle, func(m *combinev1.WebBundleManifest) { m.Files[1].MediaType = "a\r\nb" }},
		"no launch":             {CodeInvalidBundle, func(m *combinev1.WebBundleManifest) { m.Launch = nil }},
		"unknown entry point":   {CodeInvalidBundle, func(m *combinev1.WebBundleManifest) { m.Launch.EntryPoint = "x" }},
		"no title":              {CodeInvalidBundle, func(m *combinev1.WebBundleManifest) { m.Launch.Title = " " }},
		"unknown cover":         {CodeInvalidBundle, func(m *combinev1.WebBundleManifest) { m.Launch.Cover = "x" }},
		"large cover":           {CodeInvalidCover, func(m *combinev1.WebBundleManifest) { m.Launch.Cover, m.Files[1].Size = "f1", MaxCoverSize+1 }},
		"large file":            {CodeTooLarge, func(m *combinev1.WebBundleManifest) { m.Files[1].Size = MaxFileSize + 1 }},
		"large bundle":          {CodeTooLarge, func(m *combinev1.WebBundleManifest) { m.Files[1].Size = MaxBundleSize - 3 }},
		"many files": {CodeTooLarge, func(m *combinev1.WebBundleManifest) {
			m.Files = bundle(make([]string, MaxFiles+1)...).Files
		}},
	} {
		_, err := checkManifest(change(c.f))
		if wantCode(t, err, c.code); t.Failed() {
			t.Fatal(name)
		}
	}
	for name, m := range map[string]*combinev1.WebBundleManifest{
		"largest bundle": change(func(m *combinev1.WebBundleManifest) { m.Files[1].Size = MaxBundleSize - 4 }),
		"most files":     bundle(make([]string, MaxFiles)...),
	} {
		if _, err := checkManifest(m); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCheckTarget(t *testing.T) {
	good := request("job:1/2", commitA, nil)
	if _, _, err := CheckTarget(good); err != nil {
		t.Fatal(err)
	}
	for _, f := range []func(r *combinev1.BeginWebBundleUploadRequest){
		func(r *combinev1.BeginWebBundleUploadRequest) { r.ProjectId = "" },
		func(r *combinev1.BeginWebBundleUploadRequest) { r.ProjectId = ".." },
		func(r *combinev1.BeginWebBundleUploadRequest) { r.ProjectId = "a/b" },
		func(r *combinev1.BeginWebBundleUploadRequest) { r.GameId = "a/b" },
		func(r *combinev1.BeginWebBundleUploadRequest) { r.JobId = "" },
		func(r *combinev1.BeginWebBundleUploadRequest) { r.SourceSha = "main" },
		func(r *combinev1.BeginWebBundleUploadRequest) { r.SourceSha = commitA[:12] },
	} {
		bad := proto.CloneOf(good)
		f(bad)
		_, _, err := CheckTarget(bad)
		wantCode(t, err, CodeInvalidRequest)
	}
}

// The sample of the Proto module and its known digest, which all languages
// check.
func TestDigest(t *testing.T) {
	file := func(path, content, mediaType string) *combinev1.WebBundleFile {
		return &combinev1.WebBundleFile{Path: path, Sha256: sum(content), Size: int64(len(content)), MediaType: mediaType}
	}
	m := &combinev1.WebBundleManifest{
		Files: []*combinev1.WebBundleFile{
			file("levels/\U0001F98C.json", "{}", "application/json"),
			file("levels/\uFF5E.json", "[]", "application/json"),
			file("index.wasm", "wasm", "application/wasm"),
			file("index.html", "<!doctype html>", "text/html; charset=utf-8"),
			{Path: "index.pck", Sha256: sum("pck"), Size: 1610612736, MediaType: "application/octet-stream"},
			file("cover.webp", "webp", "image/webp"),
			file("Empty.txt", "", "text/plain"),
		},
		Launch: &combinev1.WebBundleLaunch{
			EntryPoint: "index.html", Title: "Antler Dash: Größe \"XL\"", Cover: "cover.webp",
			Controls: []*combinev1.WebBundleControl{{Input: "Arrow keys", Action: "Move"}, {Input: "Space", Action: "Jump"}},
		},
	}
	const want = "0b84c0e90dccc32642f2638cfa41ba5107ccf4ba9a813545dda6809ca6bf1ef7"
	if got := Digest(m); got != want {
		t.Errorf("digest = %s, want %s", got, want)
	}
	slices.Reverse(m.Files)
	if got := Digest(m); got != want {
		t.Errorf("digest depends on the order of files")
	}
	slices.Reverse(m.Launch.Controls)
	if got := Digest(m); got == want {
		t.Errorf("digest ignores the order of controls")
	}
	if _, err := checkManifest(m); err != nil {
		t.Error(err)
	}
}

func TestLargeBodyIsNotReadPastItsSize(t *testing.T) {
	onStores(t, func(e *env) {
		up := e.begin(request("job", commitA, bundle("abc"))).GetUploadId()
		endless := &countingReader{}
		_, err := e.svc.StoreFile(e.Context(), up, sum("abc"), -1, endless)
		wantCode(t, err, CodeHashMismatch)
		if endless.n > 4 {
			t.Errorf("read %d bytes of a 3-byte file", endless.n)
		}
	})
}

type countingReader struct{ n int }

func (c *countingReader) Read(p []byte) (int, error) {
	c.n += len(p)
	return copy(p, bytes.Repeat([]byte("x"), len(p))), nil
}

// Only the caller and owner that began an upload get it back. Nobody else may
// begin one for the same job while it is in progress, except over a session
// from before uploads were bound to their caller.
func TestBeginBindsUploader(t *testing.T) {
	onStores(t, func(e *env) {
		req := func(kind, owner string, files ...string) *combinev1.BeginWebBundleUploadRequest {
			r := request("job", commitA, bundle(files...))
			if owner != "" {
				r.Owner = &combinev1.UploadOwner{Kind: kind, Id: owner}
			}
			return r
		}
		begin := func(caller string, r *combinev1.BeginWebBundleUploadRequest) string {
			t.Helper()
			resp, err := e.svc.Begin(e.Context(), caller, r)
			if err != nil {
				t.Fatal(err)
			}
			return resp.GetUploadId()
		}

		// A session without a caller, as from before the migration, is replaced.
		old := begin("", req("", "", "page", "wasm"))
		last := begin("sub-bot", req("user", "sub-ann", "page", "wasm"))
		if last == old {
			t.Fatal("a session without a caller was continued")
		}
		if again := begin("sub-bot", req("user", "sub-ann", "page", "wasm")); again != last {
			t.Errorf("the same uploader got %s, not %s", again, last)
		}
		e.put(last, "page")

		for _, c := range []struct{ caller, kind, owner string }{
			{"sub-bot", "agent", "sub-ann"}, {"sub-bot", "user", "sub-bob"}, {"sub-bot", "", ""}, {"sub-ops", "", ""}, {"sub-ops", "user", "sub-ann"},
		} {
			_, err := e.svc.Begin(e.Context(), c.caller, req(c.kind, c.owner, "page", "wasm"))
			wantCode(t, err, CodeJobConflict)
		}

		// New content from the same uploader replaces its own session; what is
		// stored stays.
		next := begin("sub-bot", req("user", "sub-ann", "page", "wasm2"))
		if next == last {
			t.Error("new content continued the old session")
		}
		_, err := e.svc.Complete(e.Context(), last)
		wantCode(t, err, CodeUploadNotFound)
		e.put(next, "wasm2")
		e.complete(next)
		want := domain.WebBundleUploader{Caller: "sub-bot", Owner: domain.Principal{Kind: "user", ID: "sub-ann"}}
		if _, by, err := e.svc.Target(e.Context(), next); err != nil || by != want {
			t.Errorf("the receipt has %+v, %v; want %+v", by, err, want)
		}
	})
}
