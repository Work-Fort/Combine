package appstate_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/appstate"
	"github.com/Work-Fort/Combine/internal/app/appstate/adapters/database"
	"github.com/Work-Fort/Combine/internal/app/appstate/adapters/folder"
)

func (e *env) offline() appstate.Offline {
	logger := log.New(io.Discard)
	return appstate.Offline{
		OpenStore: func(ctx context.Context) (appstate.Store, error) { return database.Open(ctx, e.dsn) },
		Files:     folder.New(e.dir, logger),
		Logger:    logger,
	}
}

func (e *env) export() []byte {
	e.Helper()
	var b bytes.Buffer
	if _, err := e.offline().Export(e.Context(), &b, false); err != nil {
		e.Fatal(err)
	}
	return b.Bytes()
}

// elsewhere returns an env with an empty database and folder.
func (e *env) elsewhere() *env {
	e.Helper()
	dir := filepath.Join(e.TempDir(), "app-state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		e.Fatal(err)
	}
	dsn := filepath.Join(e.TempDir(), "other.db")
	if e.postgres() {
		dsn = e.dsn
		resetPostgres(e.T, dsn)
	}
	return &env{T: e.T, dsn: dsn, dir: dir}
}

// dump returns all rows of all tables.
func (e *env) dump() string {
	e.Helper()
	var out []string
	for _, table := range e.store.Tables() {
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		if _, err := e.m.ExportTable(e.Context(), w, table); err != nil {
			e.Fatal(err)
		}
		r := tar.NewReader(&b)
		for {
			if _, err := r.Next(); err != nil {
				break
			}
			content, err := io.ReadAll(r)
			if err != nil {
				e.Fatal(err)
			}
			for line := range strings.Lines(string(content)) {
				out = append(out, table+" "+line)
			}
		}
	}
	slices.Sort(out)
	return strings.Join(out, "")
}

// Every table must be in an export.
func TestTablesAreComplete(t *testing.T) {
	onStores(t, func(e *env) {
		query := `SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'app_state_%'`
		if e.postgres() {
			query = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_name LIKE 'app_state_%'`
		}
		rows, err := e.tables().QueryContext(e.Context(), query)
		if err != nil {
			e.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				e.Fatal(err)
			}
			got = append(got, name)
		}
		if err := rows.Err(); err != nil {
			e.Fatal(err)
		}
		want := append([]string{versionTable}, e.store.Tables()...)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			e.Errorf("tables = %v, want %v", got, want)
		}
	})
}

func TestExportAndImport(t *testing.T) {
	onStores(t, func(e *env) {
		g, bobs, deleted := e.slotOf("ann", `Ä "one" %`), e.slotOf("bob", "bob's"), e.slotOf("ann", "deleted")
		e.save(g, 0, "k1", "ä/b.txt", "first", "empty", "")
		want := e.save(g, 1, "k2", "ä/b.txt", "second", "copy", "second")
		stale := e.begin(g, 0, "stale", index("a", "conflict"))
		e.put(g, stale.GetWriteId(), "conflict")
		e.conflict(e.complete(g, stale.GetWriteId()))
		e.share("bob", e.save(bobs, 0, "k1", "a", "first").GetId(), "ann")
		pending := e.begin(g, 2, "pending", index("a", "sent", "b", "not sent"))
		e.put(g, pending.GetWriteId(), "sent")
		e.ok("ann", "DELETE", "slots/"+deleted.GetSlotId(), "", &combinev1.DeleteAppStateSlotResponse{})
		e.stored(6)

		if _, err := e.offline().Export(e.Context(), io.Discard, false); !errors.Is(err, appstate.ErrInUse) {
			e.Errorf("export with a running server: %v", err)
		}
		before := e.dump()
		if err := e.m.Close(); err != nil {
			e.Fatal(err)
		}
		archive := e.export()

		to := e.elsewhere()
		// Neither half an archive nor a changed one leaves anything.
		for name, bad := range map[string][]byte{
			"empty":        nil,
			"cut off":      archive[:len(archive)-3*512],
			"half":         archive[:len(archive)/2],
			"changed file": bytes.Replace(archive, []byte("conflict\x00"), []byte("tampered\x00"), 1),
			"changed row":  bytes.Replace(archive, []byte(`"label":`), []byte(`"lebal":`), 1),
		} {
			if bytes.Equal(bad, archive) {
				e.Fatalf("%s: the archive did not change", name)
			}
			if _, err := to.offline().Import(e.Context(), bytes.NewReader(bad)); err == nil {
				e.Errorf("%s: imported", name)
			}
			to.stored(0)
		}

		total, err := to.offline().Import(e.Context(), bytes.NewReader(archive))
		if err != nil || total.Files != 6 || total.Rows != strings.Count(before, "\n") {
			e.Fatalf("import = %+v (%v)", total, err)
		}
		if _, err := to.offline().Import(e.Context(), bytes.NewReader(archive)); err == nil {
			e.Error("imported twice")
		}
		to = open(e.T, to.dsn, to.dir)
		if after := to.dump(); after != before {
			e.Errorf("after the import:\n%s\nbefore:\n%s", after, before)
		}
		to.stored(6)
		if got := to.load(g); !proto.Equal(got, want) {
			e.Errorf("load = %v, want %v", got, want)
		}
		if w := to.runtime("GET", "snapshots/"+want.GetId()+"/files/"+sum("second"), g, nil, nil); w.Body.String() != "second" {
			e.Errorf("file = %d %s", w.Code, w.Body)
		}
		to.hasConflicts(g, 1)
		if got := to.state("ann", "received"); !strings.Contains(got, "pending") {
			e.Errorf("the invitation is %q", got)
		}
		to.put(g, pending.GetWriteId(), "not sent")
		to.want(to.complete(g, pending.GetWriteId()), 200, "", &combinev1.CompleteAppStateWriteResponse{})
		if got, _, err := to.files.Records(); err != nil || got[deleted.GetSlotId()] == 0 {
			e.Errorf("records = %v (%v)", got, err)
		}
	})
}

// An archive is a backup too: what was deleted since stays deleted.
func TestImportAppliesDeletions(t *testing.T) {
	onStores(t, func(e *env) {
		gone, kept := e.slotOf("ann", "gone"), e.slotOf("ann", "kept")
		e.save(gone, 0, "k1", "a", "one")
		e.save(kept, 0, "k2", "a", "two")
		if err := e.m.Close(); err != nil {
			e.Fatal(err)
		}
		archive := e.export()
		e = open(e.T, e.dsn, e.dir)
		e.ok("ann", "DELETE", "slots/"+gone.GetSlotId(), "", &combinev1.DeleteAppStateSlotResponse{})
		records, err := os.ReadFile(filepath.Join(e.dir, recordsFile))
		if err != nil {
			e.Fatal(err)
		}
		if err := e.m.Close(); err != nil {
			e.Fatal(err)
		}

		to := e.elsewhere()
		if err := os.WriteFile(filepath.Join(to.dir, recordsFile), records, 0o600); err != nil {
			e.Fatal(err)
		}
		if _, err := to.offline().Import(e.Context(), bytes.NewReader(archive)); err != nil {
			e.Fatal(err)
		}
		to.stored(1)
		if got := open(e.T, to.dsn, to.dir).labels("ann", ""); got != "kept" {
			e.Errorf("ann has %q", got)
		}
	})
}

func TestExportDamagedFiles(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		e.save(g, 0, "k", "a", "missing", "b", "damaged", "c", "good")
		if err := errors.Join(
			os.Remove(e.object("ann", sum("missing"))),
			os.WriteFile(e.object("ann", sum("damaged")), []byte("DAMAGED"), 0o600),
			e.m.Close(),
		); err != nil {
			e.Fatal(err)
		}
		if _, err := e.offline().Export(e.Context(), io.Discard, false); err == nil || !strings.Contains(err.Error(), "2 stored files") {
			e.Errorf("export = %v", err)
		}
		var archive bytes.Buffer
		if total, err := e.offline().Export(e.Context(), &archive, true); err != nil || len(total.Damaged) != 2 || total.Files != 1 {
			e.Fatalf("export = %+v (%v)", total, err)
		}
		to := e.elsewhere()
		if _, err := to.offline().Import(e.Context(), &archive); err != nil {
			e.Fatal(err)
		}
		to.stored(1)
	})
}

func TestCleanup(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		e.save(g, 0, "k", "a", "known")
		// As from an older backup of the folder.
		for i := range 3 {
			content := fmt.Sprint("unknown ", i)
			temp, err := e.files.Receive(sum(content), strings.NewReader(content))
			if err != nil {
				e.Fatal(err)
			}
			if err := e.files.Keep(temp, appstate.ObjectName("bob", sum(content))); err != nil {
				e.Fatal(err)
			}
		}
		if _, _, err := e.offline().Cleanup(e.Context(), true); !errors.Is(err, appstate.ErrInUse) {
			e.Errorf("cleanup with a running server: %v", err)
		}
		if err := e.m.Close(); err != nil {
			e.Fatal(err)
		}
		for _, c := range []struct {
			remove     bool
			want, left int
		}{{false, 3, 4}, {true, 3, 1}, {true, 0, 1}} {
			if n, size, err := e.offline().Cleanup(e.Context(), c.remove); err != nil || n != c.want || size != int64(9*n) {
				e.Errorf("cleanup(%t) = %d, %d (%v)", c.remove, n, size, err)
			}
			e.stored(c.left)
		}
	})
}
