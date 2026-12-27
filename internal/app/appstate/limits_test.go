package appstate_test

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/pressly/goose/v3"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

func (e *env) refuseWrite(g *combinev1.AppStateGrant, revision int64, key string, status int, code string, pairs ...string) *combinev1.AppStateError {
	e.Helper()
	w := e.runtime("POST", "writes", nil, beginBody(g, revision, key, index(pairs...)), nil)
	e.want(w, status, code, nil)
	var se combinev1.AppStateError
	if err := wire.Unmarshal(w.Body.Bytes(), &se); err != nil {
		e.Fatal(err)
	}
	if got := w.Header().Get("Retry-After"); (got != "") != (status == http.StatusTooManyRequests) || got != "" && got != fmt.Sprint(se.GetRetryAfterSeconds()) {
		e.Errorf("Retry-After = %q, body = %v", got, &se)
	}
	return &se
}

func (e *env) write(user, key string) (w *appstate.Write, err error) {
	err = e.store.Locked(e.Context(), user, func(tx appstate.Tx) error {
		w, err = tx.WriteByKey(e.Context(), user, key)
		return err
	})
	return w, err
}

func (e *env) usage(want int64) {
	e.Helper()
	if got, err := e.m.Usage(e.Context()); err != nil || got != want {
		e.Errorf("usage = %d (%v), want %d", got, err, want)
	}
}

func (e *env) slotOf(user, label string) *combinev1.AppStateGrant {
	e.Helper()
	return grantFor(user, e.create(user, "prj_1", "app1", buildA, label))
}

// Old snapshots go with the files that only they had. The current one and
// conflicts stay.
func TestKeepSnapshots(t *testing.T) {
	onStores(t, func(e *env) {
		e.limits.KeepSnapshots = 3
		g, other := e.slotOf("ann", "one"), e.slotOf("ann", "two")
		first := e.save(g, 0, "k0", "a", "content 0", "same", "same")
		firstWrite, err := e.write("ann", "k0")
		if err != nil {
			e.Fatal(err)
		}
		e.save(other, 0, "other", "a", "content 0")
		stale := e.begin(g, 0, "stale", index("a", "conflict"))
		e.put(g, stale.GetWriteId(), "conflict")
		kept := e.conflict(e.complete(g, stale.GetWriteId())).GetSnapshotId()
		for i := 1; i < 6; i++ {
			e.save(g, int64(i), fmt.Sprint("k", i), "a", fmt.Sprint("content ", i), "same", "same")
		}
		// Contents 3 to 5, "same", the conflict, and content 0 of the other slot.
		e.stored(6)
		e.hasConflicts(g, 1)
		if got := e.load(g).GetRevision(); got != 6 {
			e.Errorf("revision = %d, want 6", got)
		}
		if _, err := e.store.SnapshotByID(e.Context(), kept); err != nil {
			e.Errorf("conflict: %v", err)
		}
		e.want(e.runtime("GET", "snapshots/"+first.GetId()+"/files/"+sum("same"), g, nil, nil), http.StatusNotFound, "not_found", nil)

		// Retries of the first write still learn that it was saved.
		if again := e.begin(g, 0, "k0", index("a", "content 0", "same", "same")); !proto.Equal(again.GetSnapshot(), first) {
			e.Errorf("retry = %v, want %v", again, first)
		}
		var done combinev1.CompleteAppStateWriteResponse
		e.want(e.complete(g, firstWrite.ID), http.StatusOK, "", &done)
		if done.GetSnapshot().GetId() != first.GetId() || done.GetSnapshot().GetRevision() != 1 {
			e.Errorf("retry = %v, want %v", &done, first)
		}

		// Only the current one stays if one is kept.
		e.limits.KeepSnapshots = 1
		e.save(g, 6, "k6", "a", "content 6")
		e.stored(3)
	})
}

// Every snapshot counts in full, and what does not fit changes nothing.
func TestUserLimit(t *testing.T) {
	onStores(t, func(e *env) {
		e.limits.UserBytes, e.limits.KeepSnapshots = 40, 2
		g, two := e.slotOf("ann", "one"), e.slotOf("ann", "two")
		ten := "0123456789"
		e.save(g, 0, "k1", "a", ten)
		e.save(two, 0, "k2", "a", ten, "b", ten) // one content, twice in this snapshot
		e.usage(30)
		current := e.load(g)

		// A write in progress reserves its size.
		open := e.begin(g, 1, "k3", index("a", "abcdefghij"))
		e.usage(40)
		se := e.refuseWrite(two, 1, "k4", http.StatusInsufficientStorage, "over_quota", "a", "x")
		if !strings.Contains(se.GetMessage(), "user's storage limit") {
			e.Errorf("message = %q", se.GetMessage())
		}
		e.put(g, open.GetWriteId(), "abcdefghij")
		e.want(e.complete(g, open.GetWriteId()), http.StatusOK, "", &combinev1.CompleteAppStateWriteResponse{})
		e.usage(40)

		// Someone else has a limit of their own, and learns nothing of this one.
		e.save(e.slotOf("bob", "bob's"), 0, "k", "a", ten)

		// A write that replaces an old snapshot of the same size still fits, but
		// a conflict replaces nothing, and is refused rather than lost: what is
		// stored stays, and the write can be completed once there is room.
		e.limits.UserBytes = 50
		stale := e.begin(g, 2, "stale", index("a", "stale save"))
		e.put(g, stale.GetWriteId(), "stale save")
		e.save(g, 2, "k5", "a", "the winner")
		e.limits.UserBytes = 40
		e.want(e.complete(g, stale.GetWriteId()), http.StatusInsufficientStorage, "over_quota", nil)
		if got := e.load(g); got.GetRevision() != 3 || got.GetId() == current.GetId() {
			e.Errorf("load = %v", got)
		}
		e.refuseWrite(g, 1, "k6", http.StatusInsufficientStorage, "over_quota", "a", "x")
		e.hasConflicts(g, 0)
		e.ok("ann", "DELETE", "slots/"+two.GetSlotId(), "", &combinev1.DeleteAppStateSlotResponse{})
		e.conflict(e.complete(g, stale.GetWriteId()))
		e.conflict(e.complete(g, stale.GetWriteId())) // charged once
		e.hasConflicts(g, 1)
		e.usage(40) // 10 of them are bob's

		// Conflicts count, and never make room for the next write.
		e.save(g, 3, "k7", "a", "0123456789")
		e.usage(40)
		e.limits.UserBytes = 30
		e.refuseWrite(g, 4, "k8", http.StatusInsufficientStorage, "over_quota", "a", "abcdefghij", "b", "x")
		e.hasConflicts(g, 1)
		if got := e.load(g).GetRevision(); got != 4 {
			e.Errorf("revision = %d, want 4", got)
		}

		// Whoever has a file somewhere gets the same answer as whoever has not.
		e.limits.UserBytes = 35
		fresh := e.slotOf("ann", "three")
		known := e.refuseWrite(fresh, 0, "k9", http.StatusInsufficientStorage, "over_quota", "a", ten)
		if unknown := e.refuseWrite(fresh, 0, "k9", http.StatusInsufficientStorage, "over_quota", "a", "9876543210"); !proto.Equal(known, unknown) {
			e.Errorf("answers differ: %v, %v", known, unknown)
		}
	})
}

func TestTotalBudget(t *testing.T) {
	onStores(t, func(e *env) {
		e.limits.TotalBytes = 45
		if got, err := e.m.Budget(e.Context()); err != nil || got != 45 {
			e.Errorf("budget = %d, %v", got, err)
		}
		grants := []*combinev1.AppStateGrant{e.slotOf("ann", "one"), e.slotOf("bob", "bob's"), e.slotOf("ann", "two"), e.slotOf("bob", "bob's too")}
		codes := make([]int, 12)
		var wg sync.WaitGroup
		for i := range codes {
			wg.Go(func() {
				codes[i] = e.runtime("POST", "writes", nil, beginBody(grants[i%4], 0, fmt.Sprint(i), index("a", "0123456789")), nil).Code
			})
		}
		wg.Wait()
		fits := 0
		for _, code := range codes {
			if code == http.StatusOK {
				fits++
			} else if code != http.StatusInsufficientStorage {
				e.Errorf("begin = %d", code)
			}
		}
		if fits != 4 {
			e.Errorf("%d writes fit, want 4", fits)
		}
		e.usage(40)
		se := e.refuseWrite(grants[1], 0, "x", http.StatusInsufficientStorage, "over_quota", "a", "0123456789")
		if !strings.Contains(se.GetMessage(), "server is out of space") {
			e.Errorf("message = %q", se.GetMessage())
		}
		e.save(grants[1], 0, "small", "a", "01234")

		// Writes that were given up reserve nothing.
		now := e.m.Clock()
		e.m.SetClock(func() time.Time { return now().Add(appstate.WriteTTL) })
		e.usage(5)
	})
}

func TestWritesPerMinute(t *testing.T) {
	onStores(t, func(e *env) {
		e.limits.SlotWritesPerMinute = 2
		g, two := e.slotOf("ann", "one"), e.slotOf("ann", "two")
		now := e.m.Clock()()
		e.m.SetClock(func() time.Time { return now })
		e.save(g, 0, "k1", "a", "1")
		now = now.Add(20 * time.Second)
		e.save(g, 1, "k2", "a", "2")
		now = now.Add(20*time.Second + time.Millisecond)
		if se := e.refuseWrite(g, 2, "k3", http.StatusTooManyRequests, "too_many_requests", "a", "3"); se.GetRetryAfterSeconds() != 20 {
			e.Errorf("retry after %d s, want 20", se.GetRetryAfterSeconds())
		}
		// Retries and other slots are free.
		if again := e.begin(g, 1, "k2", index("a", "2")); again.GetSnapshot().GetRevision() != 2 {
			e.Errorf("retry = %v", again)
		}
		e.save(two, 0, "other", "a", "1")
		now = now.Add(20 * time.Second)
		e.save(g, 2, "k3", "a", "3")
	})
}

// A write that is stale is not kept once its slot or grant is gone.
func TestNoConflictWithoutGrant(t *testing.T) {
	onStores(t, func(e *env) {
		stale := func(g *combinev1.AppStateGrant, key string) string {
			e.save(g, 0, key, "a", key)
			begun := e.begin(g, 0, key+" stale", index("a", key+" stale"))
			e.put(g, begun.GetWriteId(), key+" stale")
			return begun.GetWriteId()
		}
		deleted, ended := e.slotOf("ann", "deleted"), e.slotOf("bob", "ended")
		one, two := stale(deleted, "one"), stale(ended, "two")
		bobs := proto.Clone(deleted).(*combinev1.AppStateGrant)
		bobs.UserId = "bob"
		e.want(e.complete(bobs, one), http.StatusNotFound, "not_found", nil)
		e.want(e.complete(ended, one), http.StatusNotFound, "not_found", nil)

		e.ok("ann", "DELETE", "slots/"+deleted.GetSlotId(), "", &combinev1.DeleteAppStateSlotResponse{})
		e.rights["bob"] = nil
		e.want(e.complete(deleted, one), http.StatusNotFound, "not_found", nil)
		e.want(e.complete(ended, two), http.StatusNotFound, "not_found", nil)
		e.hasConflicts(ended, 0)
		e.stored(2)
	})
}

func (e *env) migrations() (*goose.Provider, error) {
	dialect := goose.DialectSQLite3
	if e.postgres() {
		dialect = goose.DialectPostgres
	}
	return goose.NewProvider(dialect, e.tables(), os.DirFS("adapters/database/migrations"), goose.WithTableName(versionTable), goose.WithDisableGlobalRegistry(true))
}

// The tables of the version before get their sizes, and both directions work.
func TestMigrateLimits(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		snap := e.save(g, 0, "k1", "a", "12345", "b", "12345")
		stale := e.begin(g, 0, "stale", index("a", "stale"))
		e.put(g, stale.GetWriteId(), "stale")
		e.conflict(e.complete(g, stale.GetWriteId()))
		e.begin(g, 1, "open", index("a", "123"))
		e.usage(18)

		p, err := e.migrations()
		if err != nil {
			e.Fatal(err)
		}
		if _, err := p.DownTo(e.Context(), 2); err != nil {
			e.Fatal(err)
		}
		if _, err := p.Up(e.Context()); err != nil {
			e.Fatal(err)
		}
		e.usage(13)
		e.hasConflicts(g, 0)
		if got := e.load(g); !proto.Equal(got, snap) {
			e.Errorf("load = %v, want %v", got, snap)
		}
		if again := e.begin(g, 0, "k1", index("a", "12345", "b", "12345")); !proto.Equal(again.GetSnapshot(), snap) {
			e.Errorf("retry = %v", again)
		}
		w, err := e.write("ann", "k1")
		if err != nil || w.ResultRevision != 1 || w.FinishedAt != snap.GetCreatedAt().AsTime().UnixMicro() {
			e.Errorf("write = %+v, %v", w, err)
		}
	})
}
