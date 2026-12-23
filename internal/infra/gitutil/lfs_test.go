package git

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"charm.land/log/v2"
	"github.com/charmbracelet/git-lfs-transfer/transfer"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/internal/infra/storage"
)

// Bad uploads over SSH are refused, and a good one can follow on the same
// connection.
func TestLFSTransferUploadChecksContent(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	repo := &domain.Repo{Name: "app"}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	const content = "the right content"
	p, err := lfs.GeneratePointer(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}

	var in, out bytes.Buffer
	client := transfer.NewPktline(nil, &in, nil)
	put := func(chunks ...string) {
		t.Helper()
		if err := client.WritePacketText("put-object " + p.Oid); err != nil {
			t.Fatal(err)
		}
		if err := client.WritePacketText("size=" + strconv.Itoa(len(content))); err != nil {
			t.Fatal(err)
		}
		if err := client.WriteDelim(); err != nil {
			t.Fatal(err)
		}
		for _, c := range chunks {
			if err := client.WritePacket([]byte(c)); err != nil {
				t.Fatal(err)
			}
		}
		if err := client.WriteFlush(); err != nil {
			t.Fatal(err)
		}
	}
	put("the wrong content")
	put(content[:5])
	put(content, "and", strings.Repeat("more", 10000))

	dir := t.TempDir()
	ctx := config.WithContext(t.Context(), &config.Config{DataPath: dir})
	ctx = domain.WithRepoContext(domain.WithStoreContext(ctx, st), repo)
	ctx = log.WithContext(ctx, log.New(io.Discard))
	run := func() string {
		t.Helper()
		out.Reset()
		if err := LFSTransfer(ctx, ServiceCommand{Stdin: &in, Stdout: &out, Args: []string{"app", lfs.OperationUpload}}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	files := func() (files []string) {
		_ = filepath.WalkDir(filepath.Join(dir, "lfs"), func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files = append(files, p)
			}
			return err
		})
		return files
	}

	if got := run(); strings.Count(got, "status 400") != 3 || strings.Contains(got, "status 200") {
		t.Errorf("bad uploads: %q", got)
	}
	if objs, err := st.ListLFSObjects(t.Context(), repo.ID); err != nil || len(objs) != 0 {
		t.Errorf("recorded %d objects, %v", len(objs), err)
	}
	if left := files(); len(left) != 0 {
		t.Errorf("left %v", left)
	}

	put(content, "and more")
	put(content)
	if got := run(); strings.Count(got, "status 400") != 1 || strings.Count(got, "status 200") != 1 {
		t.Errorf("good upload after a bad one: %q", got)
	}
	if obj, err := st.GetLFSObjectByOid(t.Context(), repo.ID, p.Oid); err != nil || obj.Size != p.Size {
		t.Errorf("recorded %+v, %v", obj, err)
	}
	if stored := files(); len(stored) != 1 || !strings.HasSuffix(stored[0], filepath.Join("objects", p.RelativePath())) {
		t.Errorf("files = %v", stored)
	}
}

// An object ID that is a path never reaches a file outside the repository's
// objects.
func TestLFSTransferDownloadRefusesPaths(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	repo := &domain.Repo{Name: "app"}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	objects := filepath.Join(dir, "lfs", strconv.FormatInt(repo.ID, 10), "objects")
	if err := os.MkdirAll(objects, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret"), []byte("top secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	const oid = "../../secret"
	// Without the check this ID names the file.
	if _, err := os.Stat(filepath.Join(objects, transfer.Pointer{Oid: oid}.RelativePath())); err != nil {
		t.Fatal(err)
	}

	ctx := config.WithContext(t.Context(), &config.Config{DataPath: dir})
	ctx = domain.WithRepoContext(domain.WithStoreContext(ctx, st), repo)
	ctx = log.WithContext(ctx, log.New(io.Discard))

	var in, out bytes.Buffer
	client := transfer.NewPktline(nil, &in, nil)
	if err := client.WritePacketText("get-object " + oid); err != nil {
		t.Fatal(err)
	}
	if err := client.WriteFlush(); err != nil {
		t.Fatal(err)
	}
	// The connection may end with an error; what counts is what was sent.
	_ = LFSTransfer(ctx, ServiceCommand{Stdin: &in, Stdout: &out, Args: []string{"app", lfs.OperationDownload}})
	if got := out.String(); strings.Contains(got, "top secret") || strings.Contains(got, "status 200") {
		t.Errorf("answer = %q", got)
	}

	tr := &lfsTransfer{ctx: ctx, store: st, repo: repo, storage: storage.NewLocalStorage(filepath.Dir(objects))}
	items, err := tr.Batch("", []transfer.BatchItem{{Pointer: transfer.Pointer{Oid: oid, Size: 10}}}, nil)
	if err != nil || len(items) != 1 || items[0].Present {
		t.Errorf("Batch = %+v, %v", items, err)
	}
	if objs, err := st.ListLFSObjects(t.Context(), repo.ID); err != nil || len(objs) != 0 {
		t.Errorf("recorded %d objects, %v", len(objs), err)
	}
}

// Files without a row are checked before they are recorded, with their real size.
func TestLFSTransferBatchChecksUnrecordedFiles(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	repo := &domain.Repo{Name: "app"}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	strg := storage.NewLocalStorage(t.TempDir())
	const content = "the right content"
	good, err := lfs.GeneratePointer(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	bad := lfs.Pointer{Oid: strings.Repeat("0", 64), Size: good.Size}
	for _, p := range []lfs.Pointer{good, bad} {
		if _, err := strg.Put("objects/"+p.RelativePath(), strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
	}

	tr := &lfsTransfer{ctx: t.Context(), store: st, repo: repo, storage: strg}
	items, err := tr.Batch("", []transfer.BatchItem{
		{Pointer: transfer.Pointer{Oid: good.Oid, Size: 999}},
		{Pointer: transfer.Pointer{Oid: bad.Oid, Size: bad.Size}},
	}, nil)
	if err != nil || !items[0].Present || items[1].Present {
		t.Errorf("Batch = %+v, %v", items, err)
	}
	if objs, err := st.ListLFSObjects(t.Context(), repo.ID); err != nil || len(objs) != 1 || objs[0].Oid != good.Oid || objs[0].Size != good.Size {
		t.Errorf("recorded %+v, %v", objs, err)
	}
	if aside, err := strg.List("corrupt"); err != nil || len(aside) != 1 {
		t.Errorf("moved aside: %v, %v", aside, err)
	}
}

// A session opened for download changes nothing: read access was enough to
// open it, so uploads and lock changes are refused.
func TestLFSTransferDownloadSessionRefusesWrites(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	repo := &domain.Repo{Name: "app"}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	const content = "anonymous content"
	p, err := lfs.GeneratePointer(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}

	var in, out bytes.Buffer
	client := transfer.NewPktline(nil, &in, nil)
	for _, err := range []error{
		client.WritePacketText("put-object " + p.Oid),
		client.WritePacketText("size=" + strconv.Itoa(len(content))),
		client.WriteDelim(),
		client.WritePacket([]byte(content)),
		client.WriteFlush(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	dir := t.TempDir()
	ctx := config.WithContext(t.Context(), &config.Config{DataPath: dir})
	ctx = domain.WithRepoContext(domain.WithStoreContext(ctx, st), repo)
	ctx = log.WithContext(ctx, log.New(io.Discard))
	if err := LFSTransfer(ctx, ServiceCommand{Stdin: &in, Stdout: &out, Args: []string{"app", lfs.OperationDownload}}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Contains(got, "status 200") || !strings.Contains(got, "status 403") {
		t.Errorf("upload in a download session: %q", got)
	}
	if objs, err := st.ListLFSObjects(t.Context(), repo.ID); err != nil || len(objs) != 0 {
		t.Errorf("recorded %d objects, %v", len(objs), err)
	}

	locks := &lfsLockBackend{lfsTransfer: &lfsTransfer{ctx: ctx, store: st, logger: log.New(io.Discard), repo: repo, op: lfs.OperationDownload}, identity: &domain.Identity{ID: "someone"}}
	if _, err := locks.Create("big.bin", "refs/heads/main"); !errors.Is(err, transfer.ErrForbidden) {
		t.Errorf("lock in a download session: %v", err)
	}
	if err := locks.Unlock(&LFSLock{lock: &domain.LFSLock{ID: 1}, backend: locks}); !errors.Is(err, transfer.ErrForbidden) {
		t.Errorf("unlock in a download session: %v", err)
	}
}
