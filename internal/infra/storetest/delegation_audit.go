package storetest

import (
	"reflect"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// DelegationAudit tests how s stores the calls on behalf of others. It must not
// hold any yet.
func DelegationAudit(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	at := time.Unix(1_800_000_000, 0)
	old := &domain.DelegationAudit{
		ID: "a-1", CallerID: "flow", CallerAuthMethod: "mtls", ActorIssuer: "https://id.example.test", ActorSubject: "person-1", ActorKind: domain.PrincipalUser,
		Operation: "delegate:repo-create", TeamID: "tm_1", ProjectID: "prj-1", Target: "orbit", PlanID: "p", RunID: "r", StepID: "s",
		Result: domain.DelegationAllowed, CreatedAt: at,
	}
	recent := &domain.DelegationAudit{
		ID: "a-2", CallerID: "flow", CallerAuthMethod: "mtls", ActorIssuer: "urn:workfort:hive:agents", ActorSubject: "agt-1", ActorKind: domain.PrincipalAgent,
		Operation: "delegate:repo-create", TeamID: "tm_1", InstanceID: "i", WorkItemID: "w", ActionID: "x", PolicyRevision: 1 << 40,
		Result: domain.DelegationRefused, Detail: "why", CreatedAt: at.Add(time.Minute),
	}
	for _, a := range []*domain.DelegationAudit{old, recent} {
		if err := s.CreateDelegationAudit(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	for limit, want := range map[int][]*domain.DelegationAudit{1: {recent}, 5: {recent, old}} {
		got, err := s.ListDelegationAudit(ctx, limit)
		if err != nil || len(got) != len(want) {
			t.Fatalf("list %d = %d records, %v", limit, len(got), err)
		}
		for i := range want {
			if !got[i].CreatedAt.Equal(want[i].CreatedAt) {
				t.Errorf("record %d at %s, want %s", i, got[i].CreatedAt, want[i].CreatedAt)
			}
			got[i].CreatedAt = want[i].CreatedAt
			if !reflect.DeepEqual(got[i], want[i]) {
				t.Errorf("record %d = %+v, want %+v", i, got[i], want[i])
			}
		}
	}
}
