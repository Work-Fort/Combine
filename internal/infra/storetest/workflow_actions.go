package storetest

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// WorkflowActions checks domain.WorkflowActionStore.
func WorkflowActions(t *testing.T, st domain.Store) {
	ctx := t.Context()
	at := time.UnixMilli(1_800_000_000_000)
	one, two, unknown := uuid.NewString(), uuid.NewString(), uuid.NewString()
	// open returns which of these are open: other tests may use the same database.
	open := func() (ids []string) {
		t.Helper()
		all, err := st.ListOpenWorkflowActions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range all {
			if a.ID == one || a.ID == two {
				ids = append(ids, a.ID)
			}
		}
		return ids
	}
	a := &domain.WorkflowAction{
		ID:              one,
		ProvisioningKey: domain.ProvisioningKey{CallerID: "flow", ActorIssuer: "iss", ActorSubject: "p1", TeamID: "t1", Operation: "merge", Key: one},
		RequestHash:     "hash", Request: "{}", Caller: domain.ImportCaller{Scopes: []string{"a"}, AuthMethod: "mtls"},
		RepoID: 7, GrantID: "g", Work: "w", State: domain.WorkflowActionPending, CreatedAt: at, UpdatedAt: at,
	}
	if ok, err := st.ReserveWorkflowAction(ctx, a); err != nil || !ok {
		t.Fatalf("reserve = %v, %v", ok, err)
	}
	taken := *a
	taken.ID = two
	if ok, err := st.ReserveWorkflowAction(ctx, &taken); err != nil || ok {
		t.Errorf("the same key again = %v, %v", ok, err)
	}
	taken.ActorIssuer, taken.CreatedAt = "other", at.Add(time.Second)
	if ok, err := st.ReserveWorkflowAction(ctx, &taken); err != nil || !ok {
		t.Errorf("the same subject of another issuer = %v, %v", ok, err)
	}

	same := func(what string, got *domain.WorkflowAction, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !got.CreatedAt.Equal(a.CreatedAt) || !got.UpdatedAt.Equal(a.UpdatedAt) || !got.SentAt.Equal(a.SentAt) {
			t.Errorf("%s: times = %v %v %v", what, got.CreatedAt, got.UpdatedAt, got.SentAt)
		}
		c := *got
		c.CreatedAt, c.UpdatedAt, c.SentAt = a.CreatedAt, a.UpdatedAt, a.SentAt
		if !reflect.DeepEqual(&c, a) {
			t.Errorf("%s = %+v, want %+v", what, &c, a)
		}
	}
	got, err := st.GetWorkflowAction(ctx, one)
	same("by ID", got, err)
	if got := open(); !slices.Equal(got, []string{one, two}) {
		t.Errorf("open = %v", got)
	}

	a.State, a.ErrorCode, a.ErrorMessage, a.ErrorHead, a.Retryable = domain.WorkflowActionFailed, 15, "moved", "abc", true
	a.Work, a.SentAt, a.BaseSHA, a.Result, a.UpdatedAt = "w2", at.Add(time.Second), "base", `{"x":1}`, at.Add(time.Minute)
	if err := st.SaveWorkflowAction(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, err = st.FindWorkflowAction(ctx, a.ProvisioningKey)
	same("by key", got, err)
	if got := open(); !slices.Equal(got, []string{two}) {
		t.Errorf("open after a failure = %v", got)
	}
	if _, err := st.GetWorkflowAction(ctx, unknown); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("an unknown one = %v", err)
	}
	if err := st.SaveWorkflowAction(ctx, &domain.WorkflowAction{ID: unknown}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("saving an unknown one = %v", err)
	}
}
