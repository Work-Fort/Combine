package git

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/git-lfs-transfer/transfer"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
	"github.com/Work-Fort/Combine/internal/infra/policy"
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
	p, err := domain.GenerateLFSPointer(strings.NewReader(content))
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
	good, err := domain.GenerateLFSPointer(strings.NewReader(content))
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
	p, err := domain.GenerateLFSPointer(strings.NewReader(content))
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

// Another user's lock can be seen but not removed.
func TestLFSTransferLockOfAnotherUser(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	repo, other := &domain.Repo{Name: "app"}, &domain.Repo{Name: "other"}
	for _, r := range []*domain.Repo{repo, other} {
		if err := st.CreateRepo(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string]*domain.Identity{}
	for _, name := range []string{"holder", "second"} {
		if ids[name], err = st.UpsertIdentity(t.Context(), "id-"+name, name, name, domain.IdentityTypeUser); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateLFSLockForIdentity(t.Context(), repo.ID, ids["holder"].ID, "big.bin", ""); err != nil {
		t.Fatal(err)
	}
	held, err := st.GetLFSLockForPath(t.Context(), repo.ID, "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(held.ID, 10)

	send := func(who string, repo *domain.Repo, command string, args ...string) string {
		t.Helper()
		var in, out bytes.Buffer
		client := transfer.NewPktline(nil, &in, nil)
		for _, line := range append([]string{command}, args...) {
			if err := client.WritePacketText(line); err != nil {
				t.Fatal(err)
			}
		}
		if err := client.WriteFlush(); err != nil {
			t.Fatal(err)
		}
		ctx := config.WithContext(t.Context(), &config.Config{DataPath: t.TempDir()})
		ctx = domain.WithRepoContext(domain.WithStoreContext(ctx, st), repo)
		ctx = domain.WithIdentityContext(log.WithContext(ctx, log.New(io.Discard)), ids[who])
		if err := LFSTransfer(ctx, ServiceCommand{Stdin: &in, Stdout: &out, Args: []string{repo.Name, lfs.OperationUpload}}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	check := func(what, got string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q, want %q", what, got, w)
			}
		}
	}

	check("lock", send("second", repo, "lock", "path=big.bin", "refname=refs/heads/main"),
		"status 409", "id="+id, "path=big.bin", "ownername=holder", "locked-at="+held.CreatedAt.Format(time.RFC3339))
	for _, args := range [][]string{nil, {"path=big.bin"}} {
		check("list by another user", send("second", repo, "list-lock", args...), "ownername "+id+" holder", "owner "+id+" theirs")
		check("list by the holder", send("holder", repo, "list-lock", args...), "ownername "+id+" holder", "owner "+id+" ours")
	}

	check("unlock", send("second", repo, "unlock "+id), "status 403")
	check("forced unlock", send("second", repo, "unlock "+id, "force=true"), "status 403")
	// Lock IDs are shared by all repositories.
	check("unlock through another repository", send("holder", other, "unlock "+id), "status 404")
	if l, err := st.GetLFSLockByID(t.Context(), held.ID); err != nil || l.IdentityID != ids["holder"].ID {
		t.Fatalf("lock after refused unlocks: %+v, %v", l, err)
	}

	check("unlock by the holder", send("holder", repo, "unlock "+id), "status 200")
	if _, err := st.GetLFSLockByID(t.Context(), held.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("lock after unlock by the holder: %v", err)
	}
	check("unlock twice", send("holder", repo, "unlock "+id), "status 404")
}

// Rules that limit repo:write to branches also limit locks, but not uploads.
func TestLFSTransferLocksFollowBranchLimits(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	repo := &domain.Repo{Name: "app"}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.Parse([]byte(`{"combine": [
		{"repo": "app", "principals": ["limited"], "capabilities": ["repo:write"], "branches": ["feat/*"]},
		{"repo": "app", "principals": ["free"], "capabilities": ["repo:write"]},
		{"repo": "app", "principals": ["star"], "capabilities": ["repo:write"], "branches": ["*"]}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(t.Context(), st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	provider := policy.NewProvider(st, nil, policy.Bootstrap{})
	dir := t.TempDir()

	const feature, master, tag = "refs/heads/feat/x", "refs/heads/master", "refs/tags/v1"
	for _, who := range []string{"limited", "free", "star", "no policy"} {
		id, err := st.UpsertIdentity(t.Context(), who, who, who, domain.IdentityTypeUser)
		if err != nil {
			t.Fatal(err)
		}
		send := func(content, command string, args ...string) string {
			t.Helper()
			var in, out bytes.Buffer
			client := transfer.NewPktline(nil, &in, nil)
			for _, line := range append([]string{command}, args...) {
				if err := client.WritePacketText(line); err != nil {
					t.Fatal(err)
				}
			}
			if content != "" {
				if err := client.WriteDelim(); err != nil {
					t.Fatal(err)
				}
				if err := client.WritePacketText(content); err != nil {
					t.Fatal(err)
				}
			}
			if err := client.WriteFlush(); err != nil {
				t.Fatal(err)
			}
			ctx := config.WithContext(t.Context(), &config.Config{DataPath: dir})
			ctx = domain.WithRepoContext(domain.WithStoreContext(ctx, st), repo)
			ctx = domain.WithIdentityContext(log.WithContext(ctx, log.New(io.Discard)), id)
			if who != "no policy" {
				ctx = auth.ContextWithIdentity(policy.WithProviderContext(ctx, provider), auth.Identity{Subject: who, Username: who})
			}
			if err := LFSTransfer(ctx, ServiceCommand{Stdin: &in, Stdout: &out, Args: []string{repo.Name, lfs.OperationUpload}}); err != nil {
				t.Fatal(err)
			}
			return out.String()
		}
		check := func(what, got string, allowed bool, success string) {
			t.Helper()
			want := []string{success}
			if !allowed {
				want = []string{"status 403", "repo:write"}
			}
			for _, w := range want {
				if !strings.Contains(got, w) {
					t.Errorf("%s %s: %q, want %q", who, what, got, w)
				}
			}
		}

		for i, ref := range []string{feature, master, tag, ""} {
			allowed := who != "limited" || ref == feature
			var args []string
			if ref != "" {
				args = []string{"refname=" + ref}
			}
			path := fmt.Sprintf("%s-%d.bin", who, i)
			check("locks for "+ref, send("", "lock", append([]string{"path=" + path}, args...)...), allowed, "status 201")
			if _, err := st.GetLFSLockForPath(t.Context(), repo.ID, path); (err == nil) != allowed {
				t.Errorf("%s: lock for %q stored = %t", who, ref, err == nil)
			}

			// One lock was made for a branch that everybody may write to and removed
			// for ref, the other the other way round.
			for _, c := range []struct {
				made    string
				args    []string
				allowed bool
			}{
				{feature, args, allowed},
				{ref, []string{"refname=" + feature}, allowed || ref == ""},
			} {
				path := path + c.made + ".held"
				if len(c.args) == 1 {
					path += c.args[0]
				}
				if err := st.CreateLFSLockForIdentity(t.Context(), repo.ID, id.ID, path, c.made); errors.Is(err, domain.ErrAlreadyExists) {
					continue
				} else if err != nil {
					t.Fatal(err)
				}
				lock, err := st.GetLFSLockForPath(t.Context(), repo.ID, path)
				if err != nil {
					t.Fatal(err)
				}
				what := fmt.Sprintf("unlocks with %q, made for %q", c.args, c.made)
				check(what, send("", "unlock "+strconv.FormatInt(lock.ID, 10), c.args...), c.allowed, "status 200")
				if _, err := st.GetLFSLockByID(t.Context(), lock.ID); (err == nil) == c.allowed {
					t.Errorf("%s %s: lock exists = %t", who, what, err == nil)
				}
			}
		}

		content := "content of " + who
		p, err := domain.GenerateLFSPointer(strings.NewReader(content + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		check("uploads", send(content, "put-object "+p.Oid, fmt.Sprintf("size=%d", p.Size)), true, "status 200")
	}
}
