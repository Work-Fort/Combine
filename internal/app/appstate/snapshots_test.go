package appstate_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/proto"
)

func (e *env) snapshots(user, slot, query string) *combinev1.ListAppStateSnapshotsResponse {
	e.Helper()
	var resp combinev1.ListAppStateSnapshotsResponse
	e.ok(user, "GET", "slots/"+slot+"/snapshots?"+query, "", &resp)
	return &resp
}

// stale saves files from an old revision, and returns the ID of the conflict.
func (e *env) stale(g *combinev1.AppStateGrant, revision int64, key string, pairs ...string) string {
	e.Helper()
	w := e.begin(g, revision, key, index(pairs...))
	for i := 1; i < len(pairs); i += 2 {
		if slices.Contains(w.GetMissingSha256(), sum(pairs[i])) {
			e.put(g, w.GetWriteId(), pairs[i])
		}
	}
	return e.conflict(e.complete(g, w.GetWriteId())).GetSnapshotId()
}

func TestListSnapshots(t *testing.T) {
	onStores(t, func(e *env) {
		g, other := e.slotOf("ann", "one"), e.slotOf("ann", "two")
		if got := e.snapshots("ann", g.GetSlotId(), ""); !proto.Equal(got, &combinev1.ListAppStateSnapshotsResponse{}) {
			e.Errorf("empty slot = %v", got)
		}
		first := e.save(g, 0, "k1", "b", "same", "a", "first", "Z", "same")
		conflict := e.stale(g, 0, "stale", "a", "stale", "b", "same")
		empty := e.save(g, 1, "k2") // no files
		e.save(other, 0, "other", "a", "other")

		got := e.snapshots("ann", g.GetSlotId(), "").GetSnapshots()
		if len(got) != 3 || !proto.Equal(got[0], empty) || !proto.Equal(got[2], first) {
			e.Fatalf("snapshots = %v", got)
		}
		c := got[1]
		if c.GetId() != conflict || !c.GetConflict() || c.GetRevision() != 0 || c.GetBaseRevision() != 0 || c.GetSlotId() != g.GetSlotId() ||
			c.GetCreatedAt().AsTime().IsZero() || len(c.GetFiles()) != 2 || c.GetFiles()[0].GetSha256() != sum("stale") {
			e.Errorf("conflict = %v", c)
		}
		if got[0].GetConflict() || got[2].GetConflict() {
			e.Error("history is marked as a conflict")
		}
		only := e.snapshots("ann", g.GetSlotId(), "conflicts_only=true").GetSnapshots()
		if len(only) != 1 || !proto.Equal(only[0], c) {
			e.Errorf("conflicts = %v", only)
		}

		path := "slots/" + g.GetSlotId() + "/snapshots"
		none := e.refused("ann", "GET", "slots/none/snapshots", "", 404, "not_found")
		if got := e.refused("bob", "GET", path, "", 404, "not_found"); got != none {
			e.Errorf("someone else's slot = %s, want %s", got, none)
		}
		e.refused("ann", "GET", "slots/%00/snapshots", "", 404, "not_found")
		for _, q := range []string{"page_size=-1", "page_size=x", "conflicts_only=x", "page_token=!", "page_token=x", "x=%zz"} {
			e.refused("ann", "GET", path+"?"+q, "", 400, "invalid_request")
		}

		// The user's own state does not depend on access to the app.
		delete(e.rights["ann"], "prj_1")
		if got := e.snapshots("ann", g.GetSlotId(), "").GetSnapshots(); len(got) != 3 {
			e.Errorf("without access: %v", got)
		}
	})
}

func TestSnapshotPaging(t *testing.T) {
	onStores(t, func(e *env) {
		// Equal times, so that the ID has to break ties.
		e.m.SetClock(func() time.Time { return time.Unix(1_800_000_000, 0) })
		g := e.slotOf("ann", "one")
		for i := range 5 {
			e.save(g, int64(i), fmt.Sprint("k", i), "a", fmt.Sprint(i), "b", "same", "c", "same")
			e.stale(g, 0, fmt.Sprint("stale", i), "a", fmt.Sprint("stale", i), "b", "same")
		}
		for query, want := range map[string]struct{ total, pages int }{
			"page_size=4":                      {10, 3},
			"page_size=5":                      {10, 2},
			"page_size=2&conflicts_only=true":  {5, 3},
			"page_size=10&conflicts_only=true": {5, 1},
		} {
			seen, token, pages := map[string]bool{}, "", 0
			for {
				resp := e.snapshots("ann", g.GetSlotId(), query+"&page_token="+token)
				pages++
				for _, s := range resp.GetSnapshots() {
					files := 3
					if s.GetConflict() {
						files = 2
					}
					if seen[s.GetId()] || len(s.GetFiles()) != files {
						e.Errorf("%s: unexpected snapshot %v", query, s)
					}
					seen[s.GetId()] = true
				}
				if token = resp.GetNextPageToken(); token == "" || pages > 5 {
					break
				}
			}
			if len(seen) != want.total || pages != want.pages {
				e.Errorf("%s: %d snapshots on %d pages, want %v", query, len(seen), pages, want)
			}
		}
	})
}

func TestDiscardConflict(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		old := e.save(g, 0, "k1", "a", "old", "b", "same")
		current := e.save(g, 1, "k2", "a", "new", "b", "same")
		one := e.stale(g, 1, "stale1", "a", "stale 1", "b", "same")
		two := e.stale(g, 1, "stale2", "a", "stale 2")
		e.stored(5)
		e.usage(7 + 7 + 11 + 7)
		e.share("ann", one, "bob", "cat")
		toCat := e.invitations("cat", "direction=received").GetInvitations()[0].GetId()
		copied := grantFor("cat", e.accept("cat", toCat, "key"))
		e.stored(7)
		e.usage(32 + 11)

		none := e.refused("ann", "DELETE", "conflicts/none", "", 404, "not_found")
		for _, c := range [][2]string{{"ann", old.GetId()}, {"ann", current.GetId()}, {"ann", g.GetSlotId()}, {"ann", "%00"}, {"bob", one}, {"cat", one}} {
			if got := e.refused(c[0], "DELETE", "conflicts/"+c[1], "", 404, "not_found"); got != none {
				e.Errorf("%s: discard %s = %s, want %s", c[0], c[1], got, none)
			}
		}
		if code, body := e.call("", "DELETE", "conflicts/"+one, "", header{"Test-Service": "gateway"}); code != http.StatusForbidden {
			e.Errorf("gateway: discard = %d %s", code, body)
		}
		if code, body := e.call("ann", "DELETE", "conflicts/"+one, "", header{"Origin": "https://app-1.example", "Sec-Fetch-Site": "same-site"}); code != http.StatusForbidden {
			e.Errorf("app page: discard = %d %s", code, body)
		}
		e.hasConflicts(g, 2)
		e.stored(7)
		e.usage(43)
		if got := e.state("bob", "received"); got != "pending" {
			e.Errorf("invitation = %s", got)
		}

		// Only the file that nothing else uses goes, and the copy stays.
		e.ok("ann", "DELETE", "conflicts/"+one, "", &combinev1.DiscardAppStateConflictResponse{})
		e.hasConflicts(g, 1)
		e.stored(6)
		e.usage(32)
		e.content(copied, "stale 1")
		if got := e.state("bob", "received"); got != "withdrawn" {
			e.Errorf("invitation = %s", got)
		}
		if got := e.load(g); !proto.Equal(got, current) {
			e.Errorf("load = %v, want %v", got, current)
		}
		left := e.snapshots("ann", g.GetSlotId(), "").GetSnapshots()
		if len(left) != 3 || left[0].GetId() != two || !proto.Equal(left[2], old) {
			e.Errorf("snapshots = %v", left)
		}
		e.refused("ann", "DELETE", "conflicts/"+one, "", 404, "not_found")
		e.refused("ann", "POST", "snapshots/"+one+"/fork", forkBody(g.GetBuild(), "x"), 404, "not_found")

		// A late retry of the write learns the same as before, and brings nothing
		// back.
		e.want(e.runtime("POST", "writes", nil, beginBody(g, 1, "stale1", index("a", "stale 1", "b", "same")), nil), http.StatusConflict, "stale_revision", nil)
		e.hasConflicts(g, 1)

		// The user and all users together have the room again.
		size := int64(len("stale 2"))
		e.limits.UserBytes, e.limits.TotalBytes = 14+size, 32
		e.refuseWrite(g, 2, "k3", http.StatusInsufficientStorage, "over_quota", "a", "1234567")
		e.ok("ann", "DELETE", "conflicts/"+two, "", &combinev1.DiscardAppStateConflictResponse{})
		e.save(g, 2, "k3", "a", "1234567")
		e.hasConflicts(g, 0)
		e.usage(32)

		// Without access to the app too.
		e.limits.UserBytes, e.limits.TotalBytes = 1<<20, 1<<20
		id := e.stale(g, 0, "stale3", "a", "stale 3")
		delete(e.rights["ann"], "prj_1")
		e.ok("ann", "DELETE", "conflicts/"+id, "", &combinev1.DiscardAppStateConflictResponse{})
		e.usage(32)
	})
}
