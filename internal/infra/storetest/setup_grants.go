package storetest

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// SetupGrants tests how s stores the opt-in rules and grants for new teams. It must not
// hold any yet.
func SetupGrants(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	at := time.UnixMilli(1_800_000_000_123)
	admin := domain.SetupGrantActor{Subject: "admin-1", Username: "ada", Kind: domain.PrincipalUser}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Writers wait for each other, so none of the changes is lost.
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if err := s.Transaction(ctx, func(tx domain.Store) error {
				n, err := tx.LockSetupGrants(ctx)
				if err != nil {
					return err
				}
				return tx.SetSetupGrantRevision(ctx, n+1)
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n, err := s.LockSetupGrants(ctx); err != nil || n != 10 {
		t.Fatalf("revision = %d, %v, want 10", n, err)
	}

	if _, err := s.GetSetupGrantRule(ctx, "flow", "op-a"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("a rule that never was: %v", err)
	}
	cutoff := domain.TeamHistoryTip{Epoch: "e", Seq: 0, Digest: "h0"}
	rule := &domain.SetupGrantRule{
		ServicePrincipal: "flow", Operation: "op-a", State: domain.SetupRuleEnabled, Cutoff: cutoff, Observed: cutoff, Revision: 1, UpdatedBy: admin, UpdatedAt: at,
	}
	must(s.SaveSetupGrantRule(ctx, rule))
	other := *rule
	other.Operation = "op-b"
	must(s.SaveSetupGrantRule(ctx, &other))
	rule.State, rule.Suspension, rule.Revision, rule.UpdatedBy = domain.SetupRuleSuspended, domain.SetupHistoryMismatch, 2, domain.SetupGrantActor{}
	rule.Observed = domain.TeamHistoryTip{Epoch: "e", Seq: 1 << 40, Digest: "h9"}
	must(s.SaveSetupGrantRule(ctx, rule))

	for _, g := range [][3]string{{"flow", "op-a", "t1"}, {"flow", "op-a", "t2"}, {"flow", "op-b", "t1"}, {"hive", "op-a", "t1"}} {
		must(s.CreateSetupGrant(ctx, &domain.SetupGrant{ServicePrincipal: g[0], Operation: g[1], TeamID: g[2], RuleRevision: 1, IssuedAt: at}))
	}
	got, err := s.GetSetupGrantRule(ctx, "flow", "op-a")
	must(err)
	rule.ActiveGrants = 2
	if !got.UpdatedAt.Equal(at) {
		t.Errorf("updated at %s", got.UpdatedAt)
	}
	got.UpdatedAt = rule.UpdatedAt
	if !reflect.DeepEqual(got, rule) {
		t.Errorf("rule = %+v, want %+v", got, rule)
	}
	if rules, err := s.ListSetupGrantRules(ctx); err != nil || len(rules) != 2 || rules[1].Operation != "op-b" || rules[1].State != domain.SetupRuleEnabled {
		t.Errorf("rules = %+v, %v", rules, err)
	}

	names := func(f domain.SetupGrantFilter) (out []string) {
		t.Helper()
		grants, err := s.ListSetupGrants(ctx, f)
		must(err)
		for _, g := range grants {
			out = append(out, g.ServicePrincipal+"/"+g.Operation+"/"+g.TeamID)
		}
		return out
	}
	check := func(what string, got []string, want ...string) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %q, want %q", what, got, want)
		}
	}
	check("a page", names(domain.SetupGrantFilter{Limit: 2, After: &domain.SetupGrant{ServicePrincipal: "flow", Operation: "op-a", TeamID: "t1"}}), "flow/op-a/t2", "flow/op-b/t1")

	n, err := s.RevokeSetupGrants(ctx, domain.SetupGrantFilter{ServicePrincipal: "flow", Operations: []string{"op-a", "op-b"}, TeamIDs: []string{"t1", "t9"}}, admin, at)
	if err != nil || n != 2 {
		t.Errorf("revoked %d, %v", n, err)
	}
	// A revoked grant can neither be issued nor revoked again.
	if err := s.CreateSetupGrant(ctx, &domain.SetupGrant{ServicePrincipal: "flow", Operation: "op-a", TeamID: "t1", RuleRevision: 7, IssuedAt: at.Add(time.Hour)}); !errors.Is(err, domain.ErrSetupGrantExists) {
		t.Errorf("issued a revoked grant: %v", err)
	}
	if n, err := s.RevokeSetupGrants(ctx, domain.SetupGrantFilter{ServicePrincipal: "flow"}, domain.SetupGrantActor{Subject: "admin-2"}, at.Add(time.Hour)); err != nil || n != 1 {
		t.Errorf("revoked %d, %v", n, err)
	}
	g, err := s.GetSetupGrant(ctx, "flow", "op-a", "t1")
	must(err)
	if !g.Revoked || !g.RevokedAt.Equal(at) || g.RevokedBy != admin || !g.IssuedAt.Equal(at) || g.RuleRevision != 1 {
		t.Errorf("grant = %+v", g)
	}
	check("active grants", names(domain.SetupGrantFilter{}), "hive/op-a/t1")
	check("all grants of a team", names(domain.SetupGrantFilter{TeamIDs: []string{"t1"}, IncludeRevoked: true}), "flow/op-a/t1", "flow/op-b/t1", "hive/op-a/t1")

	if _, err := s.GetSetupGrantCall(ctx, "admin-1", "k"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("a call that never was: %v", err)
	}
	must(s.CreateSetupGrantCall(ctx, &domain.SetupGrantCall{AdminID: "admin-1", Key: "k", RequestHash: "h", Response: []byte(`{"a":1}`), CreatedAt: at}))
	if c, err := s.GetSetupGrantCall(ctx, "admin-1", "k"); err != nil || c.RequestHash != "h" || string(c.Response) != `{"a":1}` {
		t.Errorf("call = %+v, %v", c, err)
	}
	if _, err := s.GetSetupGrantCall(ctx, "admin-2", "k"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("the key of somebody else: %v", err)
	}

	for _, action := range []string{"enable", "revoke"} {
		must(s.CreateSetupGrantEvent(ctx, &domain.SetupGrantEvent{
			At: at, Actor: admin, Action: action, ServicePrincipal: "flow", Operations: []string{"op-a"}, TeamIDs: []string{"t1"}, Note: "why", Detail: "d", Revision: 3,
		}))
	}
	events, err := s.ListSetupGrantEvents(ctx, 1)
	if err != nil || len(events) != 1 || events[0].Action != "revoke" || events[0].Actor != admin || events[0].TeamIDs[0] != "t1" || events[0].Note != "why" || !events[0].At.Equal(at) {
		t.Errorf("events = %+v, %v", events, err)
	}

	// Nothing is left of a transaction that failed.
	broken := errors.New("broken")
	if err := s.Transaction(ctx, func(tx domain.Store) error {
		return errors.Join(tx.SetSetupGrantRevision(context.WithoutCancel(ctx), 99), broken)
	}); !errors.Is(err, broken) {
		t.Fatal(err)
	}
	if n, err := s.LockSetupGrants(ctx); err != nil || n != 10 {
		t.Errorf("revision = %d, %v", n, err)
	}
}
