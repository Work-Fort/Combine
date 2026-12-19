package backend

import (
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestCIStateOf(t *testing.T) {
	for _, tc := range []struct {
		s    ForgeCheckSummary
		want string
	}{
		{ForgeCheckSummary{}, ""},
		{ForgeCheckSummary{Total: 2, Passed: 1, Other: 1}, ForgeCIStateSuccess},
		{ForgeCheckSummary{Total: 1, Other: 1}, ForgeCIStateSuccess},
		{ForgeCheckSummary{Total: 2, Passed: 1, Pending: 1}, ForgeCIStatePending},
		{ForgeCheckSummary{Total: 2, Failed: 1, Pending: 1}, ForgeCIStateFailing},
	} {
		if got := ciStateOf(tc.s); got != tc.want {
			t.Errorf("ciStateOf(%+v) = %q, want %q", tc.s, got, tc.want)
		}
	}
}

func TestForgeCIStatesCacheExpiry(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	c := forgeCIStates{now: func() time.Time { return now }}
	k := ForgeCIStateKey{Repo: "org/app", SHA: "0123456"}
	c.put(k, ForgeCIStatePending, forgeCIStateTTL[ForgeCIStatePending])
	if s, ok := c.get(k); !ok || s != ForgeCIStatePending {
		t.Fatalf("get = %q %v", s, ok)
	}
	now = now.Add(forgeCIStateTTL[ForgeCIStatePending])
	if _, ok := c.get(k); ok {
		t.Fatal("expired entry served")
	}
}

func TestForgeCIStatesBatch(t *testing.T) {
	e := newPREnv(t, nil)
	if err := e.be.store.CreateRepo(t.Context(), &domain.Repo{Name: "org/local"}); err != nil {
		t.Fatal(err)
	}
	e.f.PutChecks(prRef, "aaaaaaa", []domain.ForgeCheck{{Name: "a", State: "pending", CheckID: 1}})
	e.f.PutChecks(prRef, "bbbbbbb", []domain.ForgeCheck{{Name: "b", State: "success", CheckID: 2}})
	d := e.be
	keys := []ForgeCIStateKey{
		{Repo: "org/app", SHA: "aaaaaaa"},
		{Repo: "org/app", SHA: "bbbbbbb"},
		{Repo: "org/app", SHA: "bbbbbbb"},
		{Repo: "org/app", SHA: "ccccccc"}, // not on the forge
		{Repo: "org/app", SHA: "main"},    // not a sha
		{Repo: "org/local", SHA: "aaaaaaa"},
	}
	got := d.ForgeCIStates(t.Context(), keys)
	want := map[ForgeCIStateKey]string{keys[0]: ForgeCIStatePending, keys[1]: ForgeCIStateSuccess}
	if len(got) != len(want) || got[keys[0]] != want[keys[0]] || got[keys[1]] != want[keys[1]] {
		t.Errorf("states = %v, want %v", got, want)
	}

	// A changed forge does not show until the cached summary expires.
	e.f.PutChecks(prRef, "aaaaaaa", []domain.ForgeCheck{{Name: "a", State: "success", CheckID: 1}})
	if got := d.ForgeCIStates(t.Context(), keys[:1]); got[keys[0]] != ForgeCIStatePending {
		t.Errorf("cached = %v", got)
	}
}
