package appstate_test

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

func (e *env) storedBytes() *appstate.StoredBytes {
	e.Helper()
	got, err := e.m.StoredBytes(e.Context())
	if err != nil {
		e.Fatal(err)
	}
	return got
}

// wantBytes checks what each user has, by app and in total, and what is pending.
func (e *env) wantBytes(pending int64, want map[string]appstate.UserBytes) {
	e.Helper()
	got := e.storedBytes()
	if got.Problem != "" || got.Pending == nil || *got.Pending != pending {
		e.Errorf("stored = %+v, want %d pending", got, pending)
	}
	if !maps.EqualFunc(got.Users, want, func(a, b appstate.UserBytes) bool { return a.Total == b.Total && maps.Equal(a.Apps, b.Apps) }) {
		e.Errorf("users = %v, want %v", got.Users, want)
	}
}

func TestStoredBytes(t *testing.T) {
	onStores(t, func(e *env) {
		app1, app2 := appstate.App{ProjectID: "prj_1", ID: "app1"}, appstate.App{ProjectID: "prj_1", ID: "app2"}
		e.wantBytes(0, map[string]appstate.UserBytes{})

		one, two := e.slotOf("ann", "one"), e.slotOf("ann", "two")
		other := grantFor("ann", e.create("ann", "prj_1", "app2", buildA, "other app"))
		bobs := e.slotOf("bob", "bob's")
		// Twice in a snapshot, in two slots, in two apps, and of two users.
		e.save(one, 0, "k1", "a", "0123456789", "b", "0123456789", "c", "xyz")
		e.save(two, 0, "k2", "a", "0123456789")
		e.save(other, 0, "k3", "a", "0123456789", "b", "12345")
		e.save(bobs, 0, "k4", "a", "0123456789")
		saved := map[string]appstate.UserBytes{
			"ann": {Apps: map[appstate.App]int64{app1: 13, app2: 15}, Total: 18},
			"bob": {Apps: map[appstate.App]int64{app1: 10}, Total: 10},
		}
		e.wantBytes(0, saved)

		// An open write counts nowhere, whether its files were sent or not.
		open := e.begin(one, 1, "open", index("a", "sent file", "b", "not sent", "c", "xyz"))
		e.put(one, open.GetWriteId(), "sent file")
		e.wantBytes(0, saved)

		// Once it has expired, what was sent waits for the cleanup.
		now := e.m.Clock()
		e.m.SetClock(func() time.Time { return now().Add(appstate.WriteTTL) })
		e.wantBytes(9, saved)
		if err := e.m.Sweep(e.Context()); err != nil {
			e.Fatal(err)
		}
		e.wantBytes(0, saved)

		// A conflict is kept too.
		stale := e.begin(bobs, 0, "stale", index("a", "conflict"))
		e.put(bobs, stale.GetWriteId(), "conflict")
		e.conflict(e.complete(bobs, stale.GetWriteId()))
		saved["bob"] = appstate.UserBytes{Apps: map[appstate.App]int64{app1: 18}, Total: 18}
		e.wantBytes(0, saved)

		e.ok("ann", "DELETE", "slots/"+other.GetSlotId(), "", &combinev1.DeleteAppStateSlotResponse{})
		saved["ann"] = appstate.UserBytes{Apps: map[appstate.App]int64{app1: 13}, Total: 13}
		e.wantBytes(0, saved)
		e.deleteAll("ann")
		delete(saved, "ann")
		e.wantBytes(0, saved)
	})
}

// Snapshots that are gone while their files are not, as after a failed cleanup.
func TestStoredBytesPending(t *testing.T) {
	onStores(t, func(e *env) {
		for _, user := range []string{"ann", "bob"} {
			g := e.slotOf(user, "one")
			e.save(g, 0, user, "a", "0123456789")
			e.sql(`DELETE FROM app_state_slots WHERE id = '` + g.GetSlotId() + `'`)
		}
		e.wantBytes(20, map[string]appstate.UserBytes{})

		// A file that is already gone frees nothing more.
		if err := os.Remove(e.object("bob", sum("0123456789"))); err != nil {
			e.Fatal(err)
		}
		e.wantBytes(10, map[string]appstate.UserBytes{})

		// Something that isn't readable makes the size unknown, not zero.
		dir := filepath.Dir(e.object("ann", sum("0123456789")))
		if err := os.RemoveAll(dir); err != nil {
			e.Fatal(err)
		}
		if err := os.WriteFile(dir, nil, 0o600); err != nil {
			e.Fatal(err)
		}
		if got := e.storedBytes(); got.Pending != nil || got.Problem != "" {
			e.Errorf("stored = %+v, want an unknown size", got)
		}
	})
}

func TestStoredBytesWithoutStorage(t *testing.T) {
	onStores(t, func(e *env) {
		e.save(e.slotOf("ann", "one"), 0, "k1", "a", "0123456789")
		if err := os.Rename(e.dir, e.dir+".away"); err != nil {
			e.Fatal(err)
		}
		got := e.storedBytes()
		if got.Problem == "" || got.Pending != nil || len(got.Users) != 1 || len(got.Users["ann"].Apps) != 1 {
			e.Errorf("stored = %+v, want a problem and whose app state there is", got)
		}
		// After a restart it isn't known what was deleted.
		if got, err := e.reopen().m.StoredBytes(e.Context()); err == nil {
			e.Errorf("stored = %+v, want an error", got)
		}
	})
}

func TestEachObjectUseStops(t *testing.T) {
	onStores(t, func(e *env) {
		e.save(e.slotOf("ann", "one"), 0, "k1", "a", "1", "b", "2")
		calls := 0
		err := e.store.EachObjectUse(e.Context(), 0, func(appstate.ObjectUse) error { calls++; return fs.ErrClosed })
		if !errors.Is(err, fs.ErrClosed) || calls != 1 {
			e.Errorf("%d calls, %v", calls, err)
		}
		ctx, cancel := context.WithCancel(e.Context())
		cancel()
		if got, err := e.m.StoredBytes(ctx); err == nil {
			e.Errorf("stored = %+v, want an error", got)
		}
	})
}
