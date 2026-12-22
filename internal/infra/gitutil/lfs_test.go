package git

import (
	"bytes"
	"io"
	"io/fs"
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
