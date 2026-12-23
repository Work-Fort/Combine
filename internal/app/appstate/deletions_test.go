package appstate

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
)

func (e *env) deleteAll(user string) {
	e.Helper()
	e.ok(user, "POST", "delete-all", "{}", &combinev1.DeleteAllAppStateResponse{})
}

// reopen restarts the module on the same database and folder.
func (e *env) reopen() *env {
	e.Helper()
	if err := e.m.Close(); err != nil {
		e.Fatal(err)
	}
	return open(e.T, e.dsn, e.dir)
}

func (e *env) sql(query string, args ...any) {
	e.Helper()
	if _, err := e.m.store.db.ExecContext(e.Context(), e.m.store.bind(query), args...); err != nil {
		e.Fatal(err)
	}
}

func (e *env) loadRefused(g *combinev1.AppStateGrant) {
	e.Helper()
	e.want(e.runtime("POST", "load", nil, strings.NewReader(encode(&combinev1.LoadAppStateRequest{Grant: g})), nil), http.StatusNotFound, "not_found", nil)
}

func TestDeleteAll(t *testing.T) {
	onStores(t, func(e *env) {
		one, two, bobs := e.slotOf("ann", "secret label"), e.slotOf("ann", "two"), e.slotOf("bob", "bob's")
		e.save(one, 0, "k1", "secret path", "first")
		e.save(one, 1, "k2", "a", "second")
		stale := e.begin(one, 0, "stale", index("a", "conflict"))
		e.put(one, stale.GetWriteId(), "conflict")
		e.conflict(e.complete(one, stale.GetWriteId()))
		pending := e.begin(two, 0, "pending", index("a", "sent", "b", "not sent"))
		e.put(two, pending.GetWriteId(), "sent")
		// What Bob has is his own copy, also of the same content.
		theirs := e.save(bobs, 0, "k1", "a", "first")
		e.stored(5)

		// Bob can only delete what is his, and the gateway nothing.
		if code, body := e.call("", "POST", "delete-all", `{"user_id":"ann"}`, header{"Test-Service": "gateway"}); code != http.StatusForbidden {
			e.Errorf("gateway: delete all = %d %s", code, body)
		}
		if code, _ := e.call("ann", "POST", "delete-all", "{}", header{"Origin": "https://evil.example"}); code != http.StatusForbidden {
			e.Errorf("another origin: delete all = %d", code)
		}
		e.deleteAll("carl")
		if got := e.labels("ann", ""); got != "two,secret label" && got != "secret label,two" {
			e.Errorf("ann has %q", got)
		}

		for range 2 {
			e.deleteAll("ann")
			if got := e.labels("ann", ""); got != "" {
				e.Errorf("ann still has %q", got)
			}
			e.stored(1)
		}
		e.loadRefused(one)
		e.want(e.runtime("POST", "writes", nil, beginBody(one, 2, "late", nil), nil), http.StatusNotFound, "not_found", nil)
		e.want(e.runtime("PUT", "writes/"+pending.GetWriteId()+"/files/"+sum("not sent"), two, strings.NewReader("not sent"), nil), http.StatusNotFound, "not_found", nil)
		e.want(e.complete(two, pending.GetWriteId()), http.StatusNotFound, "not_found", nil)

		w := e.runtime("GET", "snapshots/"+theirs.GetId()+"/files/"+sum("first"), bobs, nil, nil)
		if e.load(bobs).GetId() != theirs.GetId() || w.Body.String() != "first" {
			e.Errorf("bob's copy = %d %s", w.Code, w.Body)
		}
		if logged := e.log.String(); !strings.Contains(logged, "deleted app state") || strings.Contains(logged, "secret") || strings.Contains(logged, sum("first")) {
			e.Errorf("log = %s", logged)
		}
		records, err := os.ReadFile(filepath.Join(e.dir, recordsFile))
		if err != nil || !strings.Contains(string(records), one.GetSlotId()) || !strings.Contains(string(records), two.GetSlotId()) ||
			strings.Contains(string(records), "ann") {
			e.Errorf("records = %s (%v)", records, err)
		}

		// A slot made afterwards stays.
		e.save(e.slotOf("ann", "new"), 0, "k1", "a", "first")
		again := e.reopen()
		if got := again.labels("ann", ""); got != "new" {
			e.Errorf("ann has %q", got)
		}
		again.stored(2)
	})
}

// hook calls fn before the first byte of a body is read.
type hook struct {
	io.Reader
	fn func()
}

func (h *hook) Read(p []byte) (int, error) {
	if h.fn != nil {
		h.fn()
		h.fn = nil
	}
	return h.Reader.Read(p)
}

func TestDeleteDuringUpload(t *testing.T) {
	onStores(t, func(e *env) {
		deletions := map[string]func(*combinev1.AppStateGrant){
			"slot": func(g *combinev1.AppStateGrant) {
				e.ok("ann", "DELETE", "slots/"+g.GetSlotId(), "", &combinev1.DeleteAppStateSlotResponse{})
			},
			"all": func(*combinev1.AppStateGrant) { e.deleteAll("ann") },
		}
		for _, name := range []string{"slot", "all"} {
			g := e.slotOf("ann", name)
			e.save(g, 0, name+"1", "a", "old")
			begun := e.begin(g, 1, name+"2", index("a", "new"))
			body := &hook{strings.NewReader("new"), func() { deletions[name](g) }}
			e.want(e.runtime("PUT", "writes/"+begun.GetWriteId()+"/files/"+sum("new"), g, body, nil), http.StatusNotFound, "not_found", nil)
			e.want(e.complete(g, begun.GetWriteId()), http.StatusNotFound, "not_found", nil)
			e.stored(0)
		}

		// A running write of another slot keeps the file that both have.
		g, other := e.slotOf("ann", "one"), e.slotOf("ann", "other")
		e.save(g, 0, "one", "a", "shared", "b", "alone")
		begun := e.begin(other, 0, "other", index("a", "shared"))
		e.put(other, begun.GetWriteId(), "shared")
		deletions["slot"](g)
		e.stored(1)
		e.want(e.complete(other, begun.GetWriteId()), http.StatusOK, "", &combinev1.CompleteAppStateWriteResponse{})
		if w := e.runtime("GET", "snapshots/"+e.load(other).GetId()+"/files/"+sum("shared"), other, nil, nil); w.Body.String() != "shared" {
			e.Errorf("file = %d %s", w.Code, w.Body)
		}
	})
}

// A crash right after the database changed leaves files, and no line in the file
// of deletions.
func TestDeleteBreaksOff(t *testing.T) {
	onStores(t, func(e *env) {
		for i, finish := range []func(*env){
			func(e *env) {
				if err := e.m.sweep(e.Context()); err != nil {
					e.Error(err)
				}
			},
			func(e *env) { e.deleteAll("ann") },
		} {
			g := e.slotOf("ann", "one")
			e.save(g, 0, fmt.Sprint("k", i), "a", "one", "b", "two")
			if err := e.m.store.locked(e.Context(), "ann", func(tx tx) error {
				_, err := tx.deleteSlots(e.Context(), "ann", "", 1)
				return err
			}); err != nil {
				e.Fatal(err)
			}
			e.stored(2)
			e = e.reopen()
			finish(e)
			e.stored(0)
			if records, _, err := e.m.storage.readRecords(); err != nil || records[g.GetSlotId()] != 1 {
				e.Errorf("records = %v (%v)", records, err)
			}
		}
	})
}

// Deleting everything withdraws what is still open. Accepted copies are not the
// sender's any more.
func TestDeleteAllAfterSharing(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		snap := e.save(g, 0, "k", "a", "shared")
		sent := e.share("ann", snap.GetId(), "bob", "cat")
		copied := e.accept("bob", sent[0].GetId(), "key")
		e.deleteAll("bob")
		// Bob deleted his copy, which is not Ann's.
		e.content(g, "shared")
		e.refused("bob", "POST", "invitations/"+sent[0].GetId()+"/accept", acceptBody("other", ""), http.StatusConflict, "invitation_closed")
		e.loadRefused(grantFor("bob", copied))

		copied = e.accept("bob", e.share("ann", snap.GetId(), "bob")[0].GetId(), "again")
		e.deleteAll("ann")
		e.stored(1)
		e.content(grantFor("bob", copied), "shared")
		e.refused("cat", "POST", "invitations/"+sent[1].GetId()+"/accept", acceptBody("key", ""), http.StatusConflict, "invitation_closed")
		if got := e.state("cat", "received"); !strings.Contains(got, "withdrawn") {
			e.Errorf("cat's invitation is %q", got)
		}
	})
}

// Deleting everything clears the labels of what the user sent and received, but
// of nothing else.
func TestDeleteAllClearsInvitationLabels(t *testing.T) {
	onStores(t, func(e *env) {
		anns, bobs := e.slotOf("ann", "ann's"), e.slotOf("bob", "bob's")
		annSnap, bobSnap := e.save(anns, 0, "k", "a", "from ann"), e.save(bobs, 0, "k", "a", "from bob")
		e.accept("bob", e.share("ann", annSnap.GetId(), "bob")[0].GetId(), "accepted")
		declined := e.share("ann", annSnap.GetId(), "bob")[0].GetId()
		e.ok("bob", "POST", "invitations/"+declined+"/decline", "", &combinev1.DeclineAppStateInvitationResponse{})
		e.share("ann", annSnap.GetId(), "bob", "cat")
		toAnn := e.share("bob", bobSnap.GetId(), "ann", "cat")[0].GetId()

		// want compares the state and label of each, newest first.
		want := func(user, direction string, want ...string) {
			e.Helper()
			var got []string
			for _, inv := range e.invitations(user, "direction="+direction).GetInvitations() {
				got = append(got, inv.GetState()+" "+inv.GetLabel())
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				e.Errorf("%s %s = %q, want %q", user, direction, got, want)
			}
		}
		// Deleting one slot keeps the labels.
		e.ok("ann", "DELETE", "slots/"+e.slotOf("ann", "other").GetSlotId(), "", &combinev1.DeleteAppStateSlotResponse{})
		want("ann", "sent", "accepted ann's", "declined ann's", "pending ann's", "pending ann's")

		e.deleteAll("ann")
		want("ann", "sent", "accepted ", "declined ", "withdrawn ", "withdrawn ")
		want("bob", "received", "accepted ", "declined ", "withdrawn ")
		want("ann", "received", "pending ")
		want("bob", "sent", "pending ", "pending bob's")
		want("cat", "received", "pending bob's", "withdrawn ")
		// Bob's slots are his: also the copy, which has the label it was accepted with.
		if got := e.labels("bob", ""); got != "ann's,bob's" && got != "bob's,ann's" {
			e.Errorf("bob has %q", got)
		}
		e.content(bobs, "from bob")

		// Sharing again gives the pending one its label back. Ann has no slot any
		// more, but it is cleared all the same.
		if again := e.share("bob", bobSnap.GetId(), "ann")[0]; again.GetId() != toAnn || again.GetLabel() != "bob's" {
			e.Errorf("shared again = %v", again)
		}
		e.deleteAll("ann")
		want("ann", "received", "pending ")

		// A slot needs a label, so accepting asks for one.
		e.refused("ann", "POST", "invitations/"+toAnn+"/accept", acceptBody("key", ""), http.StatusBadRequest, "invalid_request")
		want("ann", "received", "pending ")
		e.ok("ann", "POST", "invitations/"+toAnn+"/accept", acceptBody("key", "mine"), &combinev1.AcceptAppStateInvitationResponse{})
		if got := e.labels("ann", ""); got != "mine" {
			e.Errorf("ann has %q", got)
		}
	})
}

// Deleting everything also clears the label a recipient gave when accepting.
func TestDeleteAllClearsAcceptLabels(t *testing.T) {
	onStores(t, func(e *env) {
		snap := e.save(e.slotOf("ann", "ann's"), 0, "k", "a", "from ann")
		inv := e.share("ann", snap.GetId(), "bob")[0].GetId()
		e.ok("bob", "POST", "invitations/"+inv+"/accept", acceptBody("key", "bob's name for it"), &combinev1.AcceptAppStateInvitationResponse{})
		count := func() (n int) {
			e.Helper()
			if err := e.m.store.db.QueryRowContext(e.Context(), e.m.store.bind(`SELECT COUNT(*) FROM app_state_invitations WHERE accept_label <> ''`)).Scan(&n); err != nil {
				e.Fatal(err)
			}
			return n
		}
		e.deleteAll("ann")
		if n := count(); n != 1 {
			e.Fatalf("after the sender deleted everything, %d accept labels, want 1", n)
		}
		e.deleteAll("bob")
		if n := count(); n != 0 {
			e.Errorf("after the recipient deleted everything, %d accept labels, want 0", n)
		}
	})
}

// Two people who invited each other delete everything at the same time.
func TestDeleteAllBothWays(t *testing.T) {
	onStores(t, func(e *env) {
		for i := range 10 {
			for from, to := range map[string]string{"ann": "bob", "bob": "ann"} {
				g := e.slotOf(from, "one")
				e.share(from, e.save(g, 0, fmt.Sprint("k", i), "a", "one").GetId(), to)
			}
			var wg sync.WaitGroup
			for _, user := range []string{"ann", "bob"} {
				wg.Go(func() {
					if err := e.m.deleteAll(e.Context(), user); err != nil {
						e.Errorf("%s: %v", user, err)
					}
				})
			}
			wg.Wait()
		}
		for _, inv := range e.invitations("ann", "direction=sent").GetInvitations() {
			if inv.GetState() != "withdrawn" || inv.GetLabel() != "" {
				e.Errorf("invitation = %v", inv)
			}
		}
	})
}

// The database comes from a backup, which has a slot that was deleted since.
func TestRestoredBackup(t *testing.T) {
	onStores(t, func(e *env) {
		gone, kept := e.slotOf("ann", "gone"), e.slotOf("ann", "kept")
		e.save(kept, 0, "k", "a", "one")
		restore := func(e *env) {
			e.sql(`DELETE FROM app_state_deletions`)
			b := gone.GetBuild()
			if err := e.m.store.insertSlot(e.Context(), e.m.store.db, slot{id: gone.GetSlotId(), userID: "ann", projectID: b.GetProjectId(), appID: b.GetAppId(), digest: b.GetBundleDigest(), label: "gone"}); err != nil {
				e.Fatal(err)
			}
		}
		e.ok("ann", "DELETE", "slots/"+gone.GetSlotId(), "", &combinev1.DeleteAppStateSlotResponse{})
		restore(e)
		if got := e.labels("ann", ""); !strings.Contains(got, "gone") {
			e.Fatalf("the test did not bring the slot back: %q", got)
		}

		// A crash cut off the last line, which must not hide the others.
		records := filepath.Join(e.dir, recordsFile)
		raw, err := os.ReadFile(records)
		if err != nil {
			e.Fatal(err)
		}
		if err := os.WriteFile(records, append(raw, "2027-01-01T00:00:00Z "+kept.GetSlotId()[:20]...), 0o600); err != nil {
			e.Fatal(err)
		}
		e = e.reopen()
		if got := e.labels("ann", ""); got != "kept" {
			e.Errorf("after the restore ann has %q", got)
		}
		e.loadRefused(gone)

		// Without the folder nobody knows what was deleted, so nothing is served.
		restore(e)
		away := e.dir + "-away"
		if err := os.Rename(e.dir, away); err != nil {
			e.Fatal(err)
		}
		e = e.reopen()
		e.refused("ann", "GET", "slots", "", http.StatusServiceUnavailable, "storage_unavailable")
		if err := os.Rename(away, e.dir); err != nil {
			e.Fatal(err)
		}
		if got := e.labels("ann", ""); got != "kept" {
			e.Errorf("once the folder is back ann has %q", got)
		}

		// The folder comes from a backup without the file: it is written again.
		if err := os.Remove(records); err != nil {
			e.Fatal(err)
		}
		e = e.reopen()
		if got, _, err := e.m.storage.readRecords(); err != nil || got[gone.GetSlotId()] == 0 {
			e.Errorf("records = %v (%v)", got, err)
		}
	})
}

// What could not be added to the file is added later.
func TestRecordsCatchUp(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		away := e.dir + "-away"
		if err := os.Rename(e.dir, away); err != nil {
			e.Fatal(err)
		}
		e.ok("ann", "DELETE", "slots/"+g.GetSlotId(), "", &combinev1.DeleteAppStateSlotResponse{})
		if err := os.Rename(away, e.dir); err != nil {
			e.Fatal(err)
		}
		if err := e.m.sweep(e.Context()); err != nil {
			e.Error(err)
		}
		if got, _, err := e.m.storage.readRecords(); err != nil || got[g.GetSlotId()] == 0 {
			e.Errorf("records = %v (%v)", got, err)
		}
	})
}
