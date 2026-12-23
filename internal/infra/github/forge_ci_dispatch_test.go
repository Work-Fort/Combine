package github

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// dispatchFake serves the dispatch endpoint and run list of check.yml.
type dispatchFake struct {
	status     int      // answer to the dispatch
	body       string   // body of that answer
	lists      []string // answers to the run list, the last one repeated
	listStatus int
	dispatches int
	listed     int
	sent       map[string]any
}

func (d *dispatchFake) forge(t *testing.T) *Forge {
	t.Helper()
	g := newFakeGitHub(t)
	g.override = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.Method + " " + r.URL.Path {
		case "POST /repos/acme/app/actions/workflows/check.yml/dispatches":
			d.dispatches++
			d.sent = nil
			if err := json.NewDecoder(r.Body).Decode(&d.sent); err != nil {
				t.Error(err)
			}
			w.WriteHeader(d.status)
			if d.body != "" {
				_, _ = w.Write([]byte(d.body))
			}
			return true
		case "GET /repos/acme/app/actions/workflows/check.yml/runs":
			q := r.URL.Query()
			since, err := time.Parse(time.RFC3339, strings.TrimPrefix(q.Get("created"), ">="))
			if age := time.Since(since); err != nil || age < 0 || age > time.Minute || q.Get("event") != "workflow_dispatch" || q.Get("branch") != "topic" {
				t.Errorf("run list query = %s", r.URL.RawQuery)
			}
			i := min(d.listed, len(d.lists)-1)
			d.listed++
			if d.listStatus != 0 {
				w.WriteHeader(d.listStatus)
				return true
			}
			_, _ = w.Write([]byte(`{"workflow_runs":[` + d.lists[i] + `]}`))
			return true
		}
		return false
	}
	f := g.forge(t, adminToken)
	f.dispatchWait = time.Millisecond
	return f
}

func TestDispatchWorkflow(t *testing.T) {
	d := &dispatchFake{status: 200, body: `{"workflow_run_id":77,"run_url":"https://api.github.com/x","html_url":"https://github.com/acme/app/actions/runs/77"}`}
	run, err := d.forge(t).DispatchWorkflow(t.Context(), appRef, domain.ForgeDispatch{Workflow: "check.yml", Ref: "topic", Inputs: map[string]string{"arch": "arm64"}})
	if err != nil || run == nil || run.ID != 77 || run.HTMLURL != "https://github.com/acme/app/actions/runs/77" {
		t.Fatalf("run = %+v, %v", run, err)
	}
	want := map[string]any{"ref": "topic", "inputs": map[string]any{"arch": "arm64"}, "return_run_details": true}
	if !reflect.DeepEqual(d.sent, want) || d.listed != 0 {
		t.Errorf("sent %v (listed %d times), want %v", d.sent, d.listed, want)
	}
}

func TestDispatchWorkflowLooksUpRun(t *testing.T) {
	const run1, run2 = `{"id":77,"html_url":"https://x/77"}`, `{"id":78}`
	for _, tc := range []struct {
		name       string
		lists      []string
		listStatus int
		wantRun    int64
		wantLists  int
	}{
		{"appears later", []string{"", "", run1}, 0, 77, 3},
		{"never appears", []string{""}, 0, 0, dispatchLookups},
		{"ambiguous", []string{run1 + "," + run2}, 0, 0, 1},
		{"list refused", []string{""}, 403, 0, dispatchLookups},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &dispatchFake{status: 204, lists: tc.lists, listStatus: tc.listStatus}
			run, err := d.forge(t).DispatchWorkflow(t.Context(), appRef, domain.ForgeDispatch{Workflow: "check.yml", Ref: "refs/heads/topic"})
			if err != nil {
				t.Fatal(err)
			}
			var got int64
			if run != nil {
				got = run.ID
			}
			if got != tc.wantRun || d.listed != tc.wantLists || d.dispatches != 1 {
				t.Errorf("run %d, %d lookups, %d dispatches; want run %d, %d lookups, 1 dispatch", got, d.listed, d.dispatches, tc.wantRun, tc.wantLists)
			}
		})
	}
}

func TestDispatchWorkflowErrors(t *testing.T) {
	var perm *domain.ForgePermissionError
	var status *StatusError
	for _, tc := range []struct {
		status   int
		message  string
		match    func(error) bool
		contains string
	}{
		{404, "Not Found", func(err error) bool { return errors.Is(err, domain.ErrForgeNotFound) }, "actions:write"},
		{422, "Workflow does not have 'workflow_dispatch' trigger", func(err error) bool { return errors.Is(err, domain.ErrForgeNotFound) }, "no workflow_dispatch trigger"},
		{422, "Unexpected inputs provided: [x]", func(err error) bool { return errors.Is(err, domain.ErrForgeDispatchRejected) }, "Unexpected inputs provided"},
		{422, "No ref found for: topic", func(err error) bool { return errors.Is(err, domain.ErrForgeDispatchRejected) }, "No ref found"},
		{403, "Resource not accessible by personal access token", func(err error) bool { return errors.As(err, &perm) && perm.Permission == "actions:write" }, "actions:write"},
		{503, "down", func(err error) bool { return errors.As(err, &status) && status.Status == 503 }, "503"},
	} {
		body, _ := json.Marshal(map[string]string{"message": tc.message})
		d := &dispatchFake{status: tc.status, body: string(body)}
		_, err := d.forge(t).DispatchWorkflow(t.Context(), appRef, domain.ForgeDispatch{Workflow: "check.yml", Ref: "topic"})
		if err == nil || !tc.match(err) || !strings.Contains(err.Error(), tc.contains) {
			t.Errorf("%d %s = %v", tc.status, tc.message, err)
		}
		if d.dispatches != 1 || d.listed != 0 {
			t.Errorf("%d %s: %d dispatches, %d lookups", tc.status, tc.message, d.dispatches, d.listed)
		}
	}
}
