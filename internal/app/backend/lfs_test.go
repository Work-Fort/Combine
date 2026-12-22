package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/internal/infra/storage"
)

// lfsSource serves contents by object ID.
type lfsSource struct {
	lfs.Client
	contents  map[string]string
	downloads int
}

func (s *lfsSource) Download(_ context.Context, ps []lfs.Pointer, cb lfs.DownloadCallback) error {
	for _, p := range ps {
		s.downloads++
		if err := cb(p, io.NopCloser(strings.NewReader(s.contents[p.Oid])), nil); err != nil {
			return err
		}
	}
	return nil
}

func TestStoreRepoMissingLFSObjectsChecksContent(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	dir := t.TempDir()
	be := New(t.Context(), st, BackendConfig{
		RepoDir: filepath.Join(dir, "repos"), DataDir: dir, GitRefFormat: git.RefFormatFiles,
	}, log.New(io.Discard))
	repo, err := be.CreateRepository(t.Context(), "app", nil, domain.RepoOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// Objects are downloaded in batches of 20.
	const count = 20
	good, bad := &lfsSource{contents: map[string]string{}}, &lfsSource{contents: map[string]string{}}
	work := t.TempDir()
	runTestGit(t, work, "init", "-b", "main")
	for i := range count {
		content := fmt.Sprintf("content %02d", i)
		p, err := lfs.GeneratePointer(strings.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		good.contents[p.Oid], bad.contents[p.Oid] = content, "another "+content[8:]
		if err := os.WriteFile(filepath.Join(work, strconv.Itoa(i)), []byte(p.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runTestGit(t, work, "add", ".")
	runTestGit(t, work, "commit", "-m", "pointers")
	runTestGit(t, work, "push", filepath.Join(dir, "repos", "app.git"), "main")

	strg := storage.NewLocalStorage(filepath.Join(dir, "lfs", strconv.FormatInt(repo.ID, 10)))
	if err := be.StoreRepoMissingLFSObjects(t.Context(), "app", bad); !errors.Is(err, lfs.ErrContentMismatch) {
		t.Errorf("wrong content: %v", err)
	}
	if objs, err := st.ListLFSObjects(t.Context(), repo.ID); err != nil || len(objs) != 0 {
		t.Errorf("recorded %d objects, %v", len(objs), err)
	}
	for oid := range bad.contents {
		if exists, err := strg.Exists(path.Join("objects", lfs.Pointer{Oid: oid}.RelativePath())); err != nil || exists {
			t.Errorf("%s: stored = %v, %v", oid, exists, err)
		}
	}

	// The second run has nothing left to download.
	for range 2 {
		if err := be.StoreRepoMissingLFSObjects(t.Context(), "app", good); err != nil {
			t.Fatal(err)
		}
	}
	if objs, err := st.ListLFSObjects(t.Context(), repo.ID); err != nil || len(objs) != count || good.downloads != count {
		t.Errorf("recorded %d objects after %d downloads, %v", len(objs), good.downloads, err)
	}
}
