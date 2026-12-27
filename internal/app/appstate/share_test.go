package appstate_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

func build(project, app, digest string) *combinev1.AppStateBuild {
	return &combinev1.AppStateBuild{ProjectId: project, AppId: app, BundleDigest: digest}
}

func forkBody(to *combinev1.AppStateBuild, label string) string {
	return encode(&combinev1.ForkAppStateSnapshotRequest{Destination: to, Label: label})
}

func (e *env) fork(user, snapshot string, to *combinev1.AppStateBuild, label string) *combinev1.AppStateSlot {
	e.Helper()
	var resp combinev1.ForkAppStateSnapshotResponse
	e.ok(user, "POST", "snapshots/"+snapshot+"/fork", forkBody(to, label), &resp)
	return resp.GetSlot()
}

func (e *env) share(user, snapshot string, to ...string) []*combinev1.AppStateInvitation {
	e.Helper()
	var resp combinev1.ShareAppStateSnapshotResponse
	e.ok(user, "POST", "snapshots/"+snapshot+"/share", encode(&combinev1.ShareAppStateSnapshotRequest{RecipientUserIds: to}), &resp)
	return resp.GetInvitations()
}

func acceptBody(key, label string) string {
	return encode(&combinev1.AcceptAppStateInvitationRequest{IdempotencyKey: key, Label: label})
}

func (e *env) accept(user, invitation, key string) *combinev1.AppStateSlot {
	e.Helper()
	var resp combinev1.AcceptAppStateInvitationResponse
	e.ok(user, "POST", "invitations/"+invitation+"/accept", acceptBody(key, ""), &resp)
	return resp.GetSlot()
}

func (e *env) invitations(user, query string) *combinev1.ListAppStateInvitationsResponse {
	e.Helper()
	var resp combinev1.ListAppStateInvitationsResponse
	e.ok(user, "GET", "invitations?"+query, "", &resp)
	return &resp
}

// state returns the state of the only invitation that user sent or received.
func (e *env) state(user, direction string) string {
	e.Helper()
	got := e.invitations(user, "direction="+direction).GetInvitations()
	if len(got) != 1 {
		e.Fatalf("%s %s = %v, want one", user, direction, got)
	}
	return got[0].GetState()
}

func (e *env) content(g *combinev1.AppStateGrant, want string) {
	e.Helper()
	snap := e.load(g)
	w := e.runtime("GET", "snapshots/"+snap.GetId()+"/files/"+sum(want), g, nil, nil)
	if w.Code != http.StatusOK || w.Body.String() != want {
		e.Errorf("content = %d %q, want %q", w.Code, w.Body, want)
	}
}

func TestFork(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		first := e.save(g, 0, "k1", "a", "first", "b", "same")
		e.save(g, 1, "k2", "a", "second", "b", "same")
		stale := e.begin(g, 1, "k3", index("a", "stale"))
		e.put(g, stale.GetWriteId(), "stale")
		conflict := e.conflict(e.complete(g, stale.GetWriteId())).GetSnapshotId()
		before := e.load(g)

		s := e.fork("ann", first.GetId(), build("prj_1", "app1", buildB), " copy ")
		if s.GetId() == g.GetSlotId() || s.GetLabel() != "copy" || s.GetCurrentRevision() != 1 || s.GetSharedBy() != nil ||
			s.GetBuild().GetBundleDigest() != buildB || s.GetForkedFrom().GetSlotId() != g.GetSlotId() || !proto.Equal(s.GetForkedFrom().GetBuild(), g.GetBuild()) {
			e.Errorf("fork = %v", s)
		}
		// The files are the same, and count again.
		e.stored(4)
		e.usage(9 + 10 + 5 + 9)
		copied := grantFor("ann", s)
		e.content(copied, "first")

		// Each goes its own way.
		e.save(copied, 1, "k4", "a", "third")
		if got := e.load(g); !proto.Equal(got, before) {
			e.Errorf("the original = %v, want %v", got, before)
		}

		// A conflict becomes current in a slot of its own, and stays a conflict.
		own := e.fork("ann", conflict, g.GetBuild(), "conflict")
		e.content(grantFor("ann", own), "stale")
		e.hasConflicts(g, 1)

		path := "snapshots/" + first.GetId() + "/fork"
		e.refused("ann", "POST", path, forkBody(build("prj_1", "app2", buildA), "x"), 422, "wrong_app")
		e.refused("ann", "POST", path, forkBody(build("prj_2", "app1", buildA), "x"), 422, "wrong_app")
		e.refused("ann", "POST", path, forkBody(nil, "x"), 400, "invalid_request")
		e.refused("ann", "POST", path, forkBody(g.GetBuild(), " "), 400, "invalid_request")
		none := e.refused("ann", "POST", "snapshots/none/fork", forkBody(g.GetBuild(), "x"), 404, "not_found")
		if got := e.refused("bob", "POST", path, forkBody(g.GetBuild(), "x"), 404, "not_found"); got != none {
			e.Errorf("someone else's snapshot = %s, want %s", got, none)
		}
		e.limits.UserBytes = 0
		e.refused("ann", "POST", path, forkBody(g.GetBuild(), "x"), 507, "over_quota")
		e.limits.UserBytes = 1 << 20
		delete(e.rights["ann"], "prj_1")
		e.refused("ann", "POST", path, forkBody(g.GetBuild(), "x"), 404, "not_found")
		if got := e.labels("ann", ""); got != "conflict,copy,one" {
			e.Errorf("slots = %s", got)
		}

		// The files stay for as long as one of the slots needs them.
		e.ok("ann", "DELETE", "slots/"+g.GetSlotId(), "", &combinev1.DeleteAppStateSlotResponse{})
		e.stored(4) // first, same, third, stale
	})
}

func TestShareAndAccept(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "Level 3")
		snap := e.save(g, 0, "k1", "a", "shared", "b", "shared", "c", "")
		var shared combinev1.ShareAppStateSnapshotResponse
		e.ok("ann", "POST", "snapshots/"+snap.GetId()+"/share", encode(&combinev1.ShareAppStateSnapshotRequest{
			RecipientUserIds: []string{"cat", "bob"}, Destination: build("prj_1", "app1", buildB),
		}), &shared)
		toCat, toBob := shared.GetInvitations()[0], shared.GetInvitations()[1]
		if toCat.GetRecipient().GetUserId() != "cat" || toCat.GetRecipient().GetDisplayName() != "cat" || toBob.GetSnapshotId() != snap.GetId() ||
			toBob.GetState() != "pending" || toBob.GetExpiresAt().AsTime().Sub(toBob.GetCreatedAt().AsTime()) != e.limits.InvitationTTL {
			e.Errorf("invitations = %v", shared.GetInvitations())
		}
		// The shared snapshot is fixed: later ones do not count.
		e.save(g, 1, "k2", "a", "later")

		got := e.invitations("bob", "direction=received").GetInvitations()[0]
		want := proto.Clone(toBob).(*combinev1.AppStateInvitation)
		want.SnapshotId = ""
		if !proto.Equal(got, want) || got.GetSender().GetDisplayName() != "Ann A." || got.GetSize() != 12 || got.GetLabel() != "Level 3" ||
			got.GetSourceBuild().GetBundleDigest() != buildA || got.GetDestinationBuild().GetBundleDigest() != buildB {
			e.Errorf("received = %v, want %v", got, want)
		}

		// Nobody but the recipient can use the ID, also not once it was used.
		path := "invitations/" + toBob.GetId() + "/accept"
		none := e.refused("cat", "POST", "invitations/none/accept", acceptBody("k", ""), 404, "not_found")
		third := func() {
			e.Helper()
			for _, user := range []string{"cat", "ann"} {
				if body := e.refused(user, "POST", path, acceptBody("key", ""), 404, "not_found"); body != none {
					e.Errorf("%s: %s, want %s", user, body, none)
				}
			}
			e.refused("cat", "POST", "invitations/"+toBob.GetId()+"/decline", "", 404, "not_found")
			e.refused("bob", "POST", "invitations/"+toBob.GetId()+"/withdraw", "", 404, "not_found")
			e.refused("cat", "POST", "invitations/"+toBob.GetId()+"/withdraw", "", 404, "not_found")
		}
		third()
		e.refused("bob", "POST", path, acceptBody("", ""), 400, "invalid_request")

		slot := e.accept("bob", toBob.GetId(), "key")
		if slot.GetLabel() != "Level 3" || slot.GetCurrentRevision() != 1 || slot.GetBuild().GetBundleDigest() != buildB ||
			slot.GetSharedBy().GetUserId() != "ann" || slot.GetSharedBy().GetDisplayName() != "Ann A." ||
			slot.GetForkedFrom().GetSlotId() != "" || slot.GetForkedFrom().GetBuild().GetBundleDigest() != buildA {
			e.Errorf("accepted = %v", slot)
		}
		third()
		e.stored(3 + 2)
		e.usage(12 + 5 + 12)

		// A retry gets the same slot. Another request does not.
		if again := e.accept("bob", toBob.GetId(), "key"); !proto.Equal(again, slot) {
			e.Errorf("retry = %v, want %v", again, slot)
		}
		e.refused("bob", "POST", path, acceptBody("other", ""), 409, "invitation_closed")
		e.refused("bob", "POST", path, acceptBody("key", "other"), 409, "key_reused")
		again := e.share("ann", snap.GetId(), "bob")[0]
		e.refused("bob", "POST", "invitations/"+again.GetId()+"/accept", acceptBody("key", ""), 409, "key_reused")
		e.refused("ann", "POST", "invitations/"+toBob.GetId()+"/withdraw", "", 409, "invitation_closed")

		// The copy is Bob's: it survives the original, and forks say whose it was.
		e.ok("ann", "DELETE", "slots/"+g.GetSlotId(), "", &combinev1.DeleteAppStateSlotResponse{})
		e.stored(2)
		copied := grantFor("bob", slot)
		e.content(copied, "shared")
		fork := e.fork("bob", e.load(copied).GetId(), build("prj_1", "app1", buildA), "mine")
		if fork.GetSharedBy().GetUserId() != "ann" || fork.GetForkedFrom().GetSlotId() != slot.GetId() {
			e.Errorf("fork = %v", fork)
		}

		// Deleting the snapshot withdrew what was still open.
		e.refused("cat", "POST", "invitations/"+toCat.GetId()+"/accept", acceptBody("k", ""), 409, "invitation_closed")
		var states []string
		for _, inv := range e.invitations("ann", "direction=sent").GetInvitations() {
			states = append(states, inv.GetRecipient().GetUserId()+" "+inv.GetState())
		}
		slices.Sort(states)
		if !slices.Equal(states, []string{"bob accepted", "bob withdrawn", "cat withdrawn"}) {
			e.Errorf("states = %v", states)
		}
	})
}

func TestShareRefusals(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		snap := e.save(g, 0, "k1", "a", "x")
		path := "snapshots/" + snap.GetId() + "/share"
		e.rights["dan"] = map[string]bool{}
		many := make([]string, appstate.MaxRecipients+1)
		for i := range many {
			many[i] = fmt.Sprint("user", i)
		}
		for name, c := range map[string]struct {
			req    *combinev1.ShareAppStateSnapshotRequest
			status int
			code   string
		}{
			"nobody":         {&combinev1.ShareAppStateSnapshotRequest{}, 400, "invalid_request"},
			"too many":       {&combinev1.ShareAppStateSnapshotRequest{RecipientUserIds: many}, 400, "invalid_request"},
			"twice":          {&combinev1.ShareAppStateSnapshotRequest{RecipientUserIds: []string{"bob", "bob"}}, 400, "invalid_request"},
			"oneself":        {&combinev1.ShareAppStateSnapshotRequest{RecipientUserIds: []string{"ann"}}, 400, "invalid_request"},
			"in the past":    {&combinev1.ShareAppStateSnapshotRequest{RecipientUserIds: []string{"bob"}, ExpiresAt: timestamppb.New(time.Unix(1, 0))}, 400, "invalid_request"},
			"another app":    {&combinev1.ShareAppStateSnapshotRequest{RecipientUserIds: []string{"bob"}, Destination: build("prj_1", "app2", buildA)}, 422, "wrong_app"},
			"without access": {&combinev1.ShareAppStateSnapshotRequest{RecipientUserIds: []string{"bob", "dan"}}, 404, "not_found"},
			"unknown":        {&combinev1.ShareAppStateSnapshotRequest{RecipientUserIds: []string{"who"}}, 404, "not_found"},
		} {
			e.Run(name, func(t *testing.T) {
				sub := *e
				sub.T = t
				sub.refused("ann", "POST", path, encode(c.req), c.status, c.code)
			})
		}
		e.refused("bob", "POST", path, encode(&combinev1.ShareAppStateSnapshotRequest{RecipientUserIds: []string{"cat"}}), 404, "not_found")
		if got := e.invitations("ann", "direction=sent").GetInvitations(); len(got) != 0 {
			e.Errorf("refused shares left %v", got)
		}

		// The sender can shorten the time, not extend it. Sharing again renews.
		short := e.m.Clock()().Add(time.Hour)
		for _, c := range []struct{ ask, want time.Time }{{short, short}, {short.Add(1000 * time.Hour), time.Time{}}} {
			var resp combinev1.ShareAppStateSnapshotResponse
			e.ok("ann", "POST", path, encode(&combinev1.ShareAppStateSnapshotRequest{RecipientUserIds: []string{"bob"}, ExpiresAt: timestamppb.New(c.ask)}), &resp)
			got := resp.GetInvitations()[0].GetExpiresAt().AsTime()
			if !c.want.IsZero() && !got.Equal(c.want) || got.After(short.Add(e.limits.InvitationTTL)) {
				e.Errorf("asked for %v, got %v", c.ask, got)
			}
		}
		e.state("bob", "received")
	})
}

// Whatever stops an accept leaves the invitation open and stores nothing.
func TestAcceptThatFails(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		snap := e.save(g, 0, "k1", "a", "0123456789", "b", "other")
		inv := e.share("ann", snap.GetId(), "bob")[0]
		path := "invitations/" + inv.GetId() + "/accept"
		fails := func(status int, code string) {
			e.Helper()
			e.refused("bob", "POST", path, acceptBody("key", ""), status, code)
			if got := e.state("bob", "received"); got != "pending" {
				e.Errorf("state = %s", got)
			}
			if got := e.labels("bob", ""); got != "" {
				e.Errorf("slots = %s", got)
			}
			e.usage(15)
		}
		e.limits.UserBytes = 14
		fails(507, "over_quota")
		e.limits.UserBytes, e.limits.TotalBytes = 100, 29
		fails(507, "over_quota")
		e.limits.TotalBytes = 100
		delete(e.rights["bob"], "prj_1")
		fails(404, "not_found")
		e.rights["bob"]["prj_1"] = true
		e.stored(2)

		object := e.object("ann", sum("other"))
		if err := os.WriteFile(object, []byte("wrong"), 0o600); err != nil {
			e.Fatal(err)
		}
		fails(500, "internal")
		e.stored(2)
		if err := os.WriteFile(object, []byte("other"), 0o600); err != nil {
			e.Fatal(err)
		}

		// Access and space can go while the files are copied, too.
		access := e.m.Access()
		calls := 0
		e.m.SetAccess(accessFunc(func() (bool, error) { calls++; return calls == 1, nil }))
		fails(404, "not_found")
		if calls != 2 {
			e.Errorf("access was checked %d times, want 2", calls)
		}
		e.m.SetAccess(access)
		e.stored(2)

		e.content(grantFor("bob", e.accept("bob", inv.GetId(), "key")), "other")
		e.stored(4)
	})
}

type accessFunc func() (bool, error)

func (f accessFunc) MayUse(context.Context, string, string, string, string) (bool, error) { return f() }

func TestCloseInvitations(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		snap := e.save(g, 0, "k1", "a", "x")
		closed := func(id string) {
			e.Helper()
			e.refused("bob", "POST", "invitations/"+id+"/accept", acceptBody("key", ""), 409, "invitation_closed")
			e.refused("bob", "POST", "invitations/"+id+"/decline", "", 409, "invitation_closed")
			e.refused("ann", "POST", "invitations/"+id+"/withdraw", "", 409, "invitation_closed")
		}
		declined := e.share("ann", snap.GetId(), "bob")[0].GetId()
		var decline combinev1.DeclineAppStateInvitationResponse
		e.ok("bob", "POST", "invitations/"+declined+"/decline", "", &decline)
		if inv := decline.GetInvitation(); inv.GetState() != "declined" || inv.GetSnapshotId() != "" {
			e.Errorf("declined = %v", inv)
		}
		closed(declined)

		withdrawn := e.share("ann", snap.GetId(), "bob")[0].GetId()
		var withdraw combinev1.WithdrawAppStateInvitationResponse
		e.ok("ann", "POST", "invitations/"+withdrawn+"/withdraw", "", &withdraw)
		if inv := withdraw.GetInvitation(); inv.GetState() != "withdrawn" || inv.GetSnapshotId() != snap.GetId() {
			e.Errorf("withdrawn = %v", inv)
		}
		closed(withdrawn)

		expired := e.share("ann", snap.GetId(), "bob")[0].GetId()
		now := e.m.Clock()
		e.m.SetClock(func() time.Time { return now().Add(e.limits.InvitationTTL + time.Hour) })
		closed(expired)

		for state, want := range map[string]string{"declined": declined, "withdrawn": withdrawn, "expired": expired, "pending": "", "accepted": ""} {
			got := ""
			for _, inv := range e.invitations("bob", "direction=received&state="+state).GetInvitations() {
				got += inv.GetId()
			}
			if got != want {
				e.Errorf("%s = %q, want %q", state, got, want)
			}
		}
	})
}

func TestListInvitations(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		first := e.save(g, 0, "k1", "a", "x")
		second := e.save(g, 1, "k2", "a", "y")
		var want []string
		for _, snap := range []string{first.GetId(), second.GetId()} {
			for _, user := range []string{"bob", "cat"} {
				want = append(want, e.share("ann", snap, user)[0].GetId())
			}
		}
		slices.Reverse(want)
		var got []string
		token := ""
		for range want {
			resp := e.invitations("ann", "direction=sent&page_size=3&page_token="+url.QueryEscape(token))
			for _, inv := range resp.GetInvitations() {
				got = append(got, inv.GetId())
			}
			if token = resp.GetNextPageToken(); token == "" {
				break
			}
		}
		if !slices.Equal(got, want) {
			e.Errorf("pages = %v, want %v", got, want)
		}
		if got := e.invitations("ann", "direction=sent&snapshot_id="+first.GetId()).GetInvitations(); len(got) != 2 || got[0].GetId() != want[2] {
			e.Errorf("of one snapshot = %v", got)
		}
		if got := e.invitations("bob", "direction=received").GetInvitations(); len(got) != 2 {
			e.Errorf("received = %v", got)
		}
		for user, direction := range map[string]string{"ann": "received", "bob": "sent"} {
			if got := e.invitations(user, "direction="+direction).GetInvitations(); len(got) != 0 {
				e.Errorf("%s %s = %v", user, direction, got)
			}
		}
		for _, query := range []string{"", "direction=x", "direction=sent&state=x", "direction=received&snapshot_id=x", "direction=sent&page_size=-1", "direction=sent&page_token=x"} {
			e.refused("ann", "GET", "invitations?"+query, "", 400, "invalid_request")
		}
	})
}

// Rotation keeps what was offered to someone, until that is over.
func TestKeepSharedSnapshots(t *testing.T) {
	onStores(t, func(e *env) {
		e.limits.KeepSnapshots = 2
		g := e.slotOf("ann", "one")
		first := e.save(g, 0, "k0", "a", "first")
		inv := e.share("ann", first.GetId(), "bob")[0]
		for i := 1; i < 5; i++ {
			e.save(g, int64(i), fmt.Sprint("k", i), "a", fmt.Sprint("later", i))
		}
		e.stored(3)
		e.usage(5 + 6 + 6)
		e.content(grantFor("bob", e.accept("bob", inv.GetId(), "key")), "first")
		e.save(g, 5, "k5", "a", "later5")
		e.stored(2 + 1)

		// An expired one keeps nothing.
		e.share("ann", e.load(g).GetId(), "cat")
		now := e.m.Clock()
		e.m.SetClock(func() time.Time { return now().Add(e.limits.InvitationTTL + time.Hour) })
		e.save(g, 6, "k6", "a", "later6")
		e.save(g, 7, "k7", "a", "later7")
		e.stored(2 + 1)
	})
}

// Of accept and withdraw, exactly one wins.
func TestAcceptRacesWithdraw(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		snap := e.save(g, 0, "k", "a", "x")
		accepted := 0
		for i := range 20 {
			id := e.share("ann", snap.GetId(), "bob")[0].GetId()
			var codes [3]int
			var wg sync.WaitGroup
			start := make(chan struct{})
			for n, c := range [][3]string{
				{"bob", "accept", acceptBody(fmt.Sprint("key", i), "")},
				{"bob", "accept", acceptBody(fmt.Sprint("key", i), "")},
				{"ann", "withdraw", ""},
			} {
				wg.Go(func() {
					<-start
					codes[n], _ = e.call(c[0], "POST", "invitations/"+id+"/"+c[1], c[2], nil)
				})
			}
			close(start)
			wg.Wait()
			switch codes {
			case [3]int{200, 200, 409}:
				accepted++
			case [3]int{409, 409, 200}:
			default:
				e.Fatalf("codes = %v", codes)
			}
		}
		var resp combinev1.ListAppStateSlotsResponse
		e.ok("bob", "GET", "slots", "", &resp)
		if len(resp.GetSlots()) != accepted {
			e.Errorf("%d slots, want %d", len(resp.GetSlots()), accepted)
		}
		if got := e.invitations("ann", "direction=sent&state=accepted").GetInvitations(); len(got) != accepted {
			e.Errorf("%d accepted, want %d", len(got), accepted)
		}
	})
}

// Two users who accept from each other do not wait for each other forever.
func TestAcceptBothWays(t *testing.T) {
	onStores(t, func(e *env) {
		var wg sync.WaitGroup
		for _, c := range [][2]string{{"ann", "bob"}, {"bob", "ann"}} {
			g := e.slotOf(c[0], "one")
			snap := e.save(g, 0, "k", "a", c[0])
			for i := range 5 {
				var resp combinev1.ShareAppStateSnapshotResponse
				e.ok(c[0], "POST", "snapshots/"+snap.GetId()+"/share", encode(&combinev1.ShareAppStateSnapshotRequest{
					RecipientUserIds: []string{c[1]}, Destination: build("prj_1", "app1", strings.Repeat(fmt.Sprint(i), 64)),
				}), &resp)
				wg.Go(func() {
					id := resp.GetInvitations()[0].GetId()
					if code, body := e.call(c[1], "POST", "invitations/"+id+"/accept", acceptBody(id, ""), nil); code != http.StatusOK {
						e.Errorf("%s: %d %s", c[1], code, body)
					}
				})
			}
		}
		wg.Wait()
		e.stored(4)
	})
}

// The app gateway, and pages of other origins, can do none of this.
func TestForkAndShareAreForTheUser(t *testing.T) {
	onStores(t, func(e *env) {
		g := e.slotOf("ann", "one")
		snap := e.save(g, 0, "k", "a", "x")
		id := e.share("ann", snap.GetId(), "bob")[0].GetId()
		for _, c := range [][3]string{
			{"POST", "snapshots/" + snap.GetId() + "/fork", forkBody(g.GetBuild(), "x")},
			{"POST", "snapshots/" + snap.GetId() + "/share", encode(&combinev1.ShareAppStateSnapshotRequest{RecipientUserIds: []string{"cat"}})},
			{"GET", "invitations?direction=received", ""},
			{"POST", "invitations/" + id + "/accept", acceptBody("key", "")},
			{"POST", "invitations/" + id + "/decline", ""},
			{"POST", "invitations/" + id + "/withdraw", ""},
		} {
			code, body := e.call("", c[0], c[1], c[2], header{"Test-Service": "gateway"})
			var se combinev1.AppStateError
			if err := wire.Unmarshal([]byte(body), &se); err != nil || code != http.StatusForbidden || se.GetCode() != "forbidden" {
				e.Errorf("gateway: %s %s = %d %s", c[0], c[1], code, body)
			}
			if c[0] == "GET" {
				continue
			}
			if code, body := e.call("bob", c[0], c[1], c[2], header{"Origin": "https://app-1.example", "Sec-Fetch-Site": "same-site"}); code != http.StatusForbidden {
				e.Errorf("app page: %s %s = %d %s", c[0], c[1], code, body)
			}
		}
		if got := e.state("bob", "received"); got != "pending" {
			e.Errorf("state = %s", got)
		}
	})
}
