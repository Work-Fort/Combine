package storetest

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// WorkflowActions checks domain.WorkflowActionStore.
func WorkflowActions(t *testing.T, st domain.Store) {
	ctx := t.Context()
	at := time.UnixMilli(1_800_000_000_000)
	a := &domain.WorkflowAction{
		ID:              "op-1",
		ProvisioningKey: domain.ProvisioningKey{CallerID: "flow", ActorIssuer: "iss", ActorSubject: "p1", TeamID: "t1", Operation: "merge", Key: "k"},
		RequestHash:     "hash", Request: "{}", Caller: domain.ImportCaller{Scopes: []string{"a"}, AuthMethod: "mtls"},
		RepoID: 7, GrantID: "g", Work: "w", State: domain.WorkflowActionPending, CreatedAt: at, UpdatedAt: at,
	}
	if ok, err := st.ReserveWorkflowAction(ctx, a); err != nil || !ok {
		t.Fatalf("reserve = %v, %v", ok, err)
	}
	taken := *a
	taken.ID = "op-2"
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
	got, err := st.GetWorkflowAction(ctx, "op-1")
	same("by ID", got, err)
	if open, err := st.ListOpenWorkflowActions(ctx); err != nil || len(open) != 2 || open[0].ID != "op-1" {
		t.Errorf("open = %v, %v", open, err)
	}

	a.State, a.ErrorCode, a.ErrorMessage, a.ErrorHead, a.Retryable = domain.WorkflowActionFailed, 15, "moved", "abc", true
	a.Work, a.SentAt, a.BaseSHA, a.Result, a.UpdatedAt = "w2", at.Add(time.Second), "base", `{"x":1}`, at.Add(time.Minute)
	if err := st.SaveWorkflowAction(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, err = st.FindWorkflowAction(ctx, a.ProvisioningKey)
	same("by key", got, err)
	if open, err := st.ListOpenWorkflowActions(ctx); err != nil || len(open) != 1 || open[0].ID != "op-2" {
		t.Errorf("open after a failure = %v, %v", open, err)
	}
	if _, err := st.GetWorkflowAction(ctx, "op-3"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("an unknown one = %v", err)
	}
	if err := st.SaveWorkflowAction(ctx, &domain.WorkflowAction{ID: "op-3"}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("saving an unknown one = %v", err)
	}
}
