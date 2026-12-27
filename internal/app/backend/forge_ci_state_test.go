package backend

import (
	"maps"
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

// waitCI waits until no refresh is queued or running.
func waitCI(t *testing.T, d *Backend) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		d.ciStates.init()
		d.ciStates.mu.Lock()
		n := len(d.ciStates.pending)
		d.ciStates.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d CI state refreshes still pending", n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestForgeCIStates(t *testing.T) {
	e := newPREnv(t, nil)
	d := e.be
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	d.ciStates.now = func() time.Time { return now }
	if err := d.store.CreateRepo(t.Context(), &domain.Repo{Name: "org/local"}); err != nil {
		t.Fatal(err)
	}
	e.f.PutChecks(prRef, "aaaaaaa", []domain.ForgeCheck{{Name: "a", State: "pending", CheckID: 1}})
	e.f.PutChecks(prRef, "bbbbbbb", nil)
	keys := []ForgeCIStateKey{
		{Repo: "org/app", SHA: "aaaaaaa"},
		{Repo: "org/app", SHA: "bbbbbbb"}, // no checks
		{Repo: "org/app", SHA: "bbbbbbb"},
		{Repo: "org/app", SHA: "ccccccc"}, // not on the forge
		{Repo: "org/local", SHA: "aaaaaaa"},
		{Repo: "org/app", SHA: "main"}, // not a sha
	}
	check := func(step string, a, b string) {
		t.Helper()
		want := map[ForgeCIStateKey]string{keys[0]: a, keys[1]: b, keys[3]: ForgeCIStateUnknown, keys[4]: ForgeCIStateUnknown}
		if got := d.ForgeCIStates(keys); !maps.Equal(got, want) {
			t.Errorf("%s: states = %v, want %v", step, got, want)
		}
	}
	check("first", ForgeCIStateUnknown, ForgeCIStateUnknown)
	waitCI(t, d)
	check("refreshed", ForgeCIStatePending, "")

	// Fresh states and recent failures do not ask the forge again.
	e.f.PutChecks(prRef, "aaaaaaa", []domain.ForgeCheck{{Name: "a", State: "success", CheckID: 1}})
	calls := e.f.ChecksCalls()
	check("fresh", ForgeCIStatePending, "")
	waitCI(t, d)
	if n := e.f.ChecksCalls(); n != calls {
		t.Errorf("fresh states asked the forge %d times", n-calls)
	}

	// An outdated state is served while it is refreshed, and kept when the
	// forge fails.
	now = now.Add(forgeCIStateTTL[ForgeCIStatePending])
	e.f.DenyCI(prRef, "checks:read")
	check("outdated", ForgeCIStatePending, "")
	waitCI(t, d)
	check("forge failed", ForgeCIStatePending, "")
	e.f.DenyCI(prRef, "")
	now = now.Add(forgeCIStateErrorTTL)
	check("outdated again", ForgeCIStatePending, "")
	waitCI(t, d)
	check("refreshed again", ForgeCIStateSuccess, "")
}

func TestForgeCIStatesSurviveRestart(t *testing.T) {
	e := newPREnv(t, nil)
	e.f.PutChecks(prRef, "aaaaaaa", []domain.ForgeCheck{{Name: "a", State: "failure", CheckID: 1}})
	keys := []ForgeCIStateKey{{Repo: "org/app", SHA: "aaaaaaa"}}
	e.be.ForgeCIStates(keys)
	waitCI(t, e.be)
	calls := e.f.ChecksCalls()

	restarted := New(t.Context(), e.be.store, e.be.cfg, e.be.logger)
	if got := restarted.ForgeCIStates(keys); got[keys[0]] != ForgeCIStateFailing {
		t.Errorf("after restart = %v", got)
	}
	waitCI(t, restarted)
	if n := e.f.ChecksCalls(); n != calls {
		t.Errorf("restart asked the forge %d times", n-calls)
	}
}

// A change seen while a refresh is running makes it run again.
func TestForgeCIStatesRefreshAgainOnChange(t *testing.T) {
	e := newPREnv(t, nil)
	k := ForgeCIStateKey{Repo: "org/app", SHA: "aaaaaaa"}
	e.f.PutChecks(prRef, k.SHA, []domain.ForgeCheck{{Name: "a", State: "success", CheckID: 1}})
	release := e.f.BlockChecks()
	defer release()
	e.be.refreshForgeCIState(k, false)
	for deadline := time.Now().Add(5 * time.Second); e.f.ChecksCalls() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("refresh did not start")
		}
	}
	e.be.refreshForgeCIState(k, false)
	e.be.refreshForgeCIState(k, true)
	e.be.refreshForgeCIState(k, true)
	release()
	waitCI(t, e.be)
	if n := e.f.ChecksCalls(); n != 2 {
		t.Errorf("forge asked %d times, want 2", n)
	}
}

// A commit status "error" arrives from the forge adapter as "failure".
func TestSummarizeChecks(t *testing.T) {
	res := &ForgeChecksResult{}
	for _, state := range []string{"startup_failure", "failure", "success", "pending", "skipped"} {
		res.Checks = append(res.Checks, domain.ForgeCheck{State: state})
	}
	summarizeChecks(res)
	if want := (ForgeCheckSummary{Total: 5, Passed: 1, Failed: 2, Pending: 1, Other: 1}); res.Summary != want {
		t.Errorf("summary = %+v, want %+v", res.Summary, want)
	}
}
