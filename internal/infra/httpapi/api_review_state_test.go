package web

import (
	"net/http"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
)

func TestReviewState(t *testing.T) {
	e := newMergePolicyEnv(t, false)
	const path = "/repos/orbit/pulls/7/review-state"
	head := e.git(e.path, "rev-parse", "feature")
	get := func(user, url string) *combinev1.PullRequestReviewState {
		t.Helper()
		var st combinev1.PullRequestReviewState
		if err := wire.Unmarshal([]byte(e.want(http.StatusOK, user, "GET", url, "")), &st); err != nil {
			t.Fatal(err)
		}
		return &st
	}
	want := func(user, url string, want *combinev1.PullRequestReviewState) {
		t.Helper()
		if got := get(user, url); !proto.Equal(got, want) {
			t.Errorf("state of %s = %v, want %v", user, got, want)
		}
	}
	none := &combinev1.PullRequestReviewState{}
	want("ops", path, none)

	// ops may only read, and that is enough for a state of its own.
	drafts := []*combinev1.ReviewDraftComment{
		{Id: "d1", Path: "a.txt", Line: 1, Side: "right", Body: "Typo"},
		{Id: "d2", Path: "b.txt", Line: 2, Side: "left", Body: "Why?"},
	}
	saved := &combinev1.PullRequestReviewState{HeadSha: head, ViewedFiles: []string{"a.txt"}, Drafts: drafts}
	body := `{"head_sha":"` + head + `","viewed_files":["a.txt"],"drafts":[` +
		`{"id":"d1","path":"a.txt","line":1,"body":"Typo"},{"id":"d2","path":"b.txt","line":2,"side":"left","body":"Why?"}]}`
	for _, user := range []string{"ops", "adm"} {
		var answer combinev1.PullRequestReviewState
		if err := wire.Unmarshal([]byte(e.want(http.StatusOK, user, "PUT", path, body)), &answer); err != nil || !proto.Equal(&answer, saved) {
			t.Errorf("answer to the PUT of %s = %v, %v", user, &answer, err)
		}
		want(user, path, saved)
	}
	want("robot", path, none)
	want("ops", "/repos/orbit/pulls/6/review-state", none)

	// A review clears the drafts of its author, for its pull request only.
	e.want(http.StatusOK, "adm", "PUT", "/repos/orbit/pulls/6/review-state", body)
	e.want(http.StatusCreated, "adm", "POST", "/repos/orbit/pulls/7/reviews", `{"state":"commented","body":"ok"}`)
	want("adm", path, &combinev1.PullRequestReviewState{HeadSha: head, ViewedFiles: []string{"a.txt"}})
	want("adm", "/repos/orbit/pulls/6/review-state", saved)
	want("ops", path, saved)

	// After a push the files have to be viewed again, and the drafts are still there.
	e.git(e.path, "update-ref", "refs/heads/feature", e.git(e.path, "rev-parse", "main"))
	want("ops", path, &combinev1.PullRequestReviewState{HeadSha: head, Drafts: drafts})
	e.git(e.path, "update-ref", "refs/heads/feature", head)
	want("ops", path, saved)

	// An empty state replaces everything.
	e.want(http.StatusOK, "ops", "PUT", path, `{}`)
	want("ops", path, none)
}

func TestReviewStateRefusals(t *testing.T) {
	e := newMergePolicyEnv(t, false)
	const path = "/repos/orbit/pulls/7/review-state"
	for _, method := range []string{"GET", "PUT"} {
		e.want(http.StatusForbidden, "kazw", method, path, `{}`)
		e.want(http.StatusNotFound, "ops", method, "/repos/orbit/pulls/99/review-state", `{}`)
	}
	for _, body := range []string{
		`[]`,
		`{"viewed_files":["a.txt"]}`,
		`{"head_sha":"main","viewed_files":["a.txt"]}`,
		`{"drafts":[{"path":"a.txt","line":1,"body":"x"}]}`,
		`{"drafts":[{"id":"d","line":1,"body":"x"}]}`,
		`{"drafts":[{"id":"d","path":"a.txt","body":"x"}]}`,
		`{"drafts":[{"id":"d","path":"a.txt","line":1,"side":"up","body":"x"}]}`,
	} {
		if resp := e.want(http.StatusBadRequest, "ops", "PUT", path, body); !strings.Contains(resp, `"error"`) {
			t.Errorf("PUT %s = %s", body, resp)
		}
	}
}
