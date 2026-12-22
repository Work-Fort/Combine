package lfs_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/internal/infra/storage"
)

func TestStoreObject(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	repo := &domain.Repo{Name: "app"}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	strg := storage.NewLocalStorage(filepath.Join(root, "lfs"))
	const content = "the right content"
	good, err := lfs.GeneratePointer(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	files := func() (files []string) {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files = append(files, p)
			}
			return err
		})
		return files
	}

	for name, c := range map[string]struct {
		p       lfs.Pointer
		content string
	}{
		"wrong hash":        {good, "the wrong content"},
		"short":             {good, content[:5]},
		"long":              {good, content + "!"},
		"wrong size":        {lfs.Pointer{Oid: good.Oid, Size: good.Size + 1}, content},
		"negative size":     {lfs.Pointer{Oid: good.Oid, Size: -1}, content},
		"path as object ID": {lfs.Pointer{Oid: "../../outside", Size: good.Size}, content},
	} {
		if err := lfs.StoreObject(t.Context(), st, strg, repo.ID, c.p, strings.NewReader(c.content)); !errors.Is(err, lfs.ErrContentMismatch) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := st.GetLFSObjectByOid(t.Context(), repo.ID, c.p.Oid); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s: recorded, %v", name, err)
		}
		if left := files(); len(left) != 0 {
			t.Errorf("%s: left %v", name, left)
		}
	}

	// The second time is like losing a race against another upload.
	for range 2 {
		if err := lfs.StoreObject(t.Context(), st, strg, repo.ID, good, strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		stored := files()
		if len(stored) != 1 {
			t.Fatalf("files = %v", stored)
		}
		if got, err := os.ReadFile(stored[0]); err != nil || string(got) != content {
			t.Errorf("stored %q, %v", got, err)
		}
	}
}
