package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpstreamIssuesCLI(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	const base = "/api/v1/repos/org/app/upstream/issues"
	const issue = `{"number":"7","title":"Crash","state":"open","author":"octocat","labels":["bug","p1"],"comments_count":3,"url":"https://github.com/acme/app/issues/7"`
	var last string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		last = r.Method + " " + r.URL.RequestURI() + " " + string(data)
		answer := map[string]string{
			"GET " + base:                  `{"repo":"org/app","issues":[` + issue + `},{"number":"5","title":"Old","state":"closed","state_reason":"not_planned"}],"next_cursor":"1.9"}`,
			"GET " + base + "/7":           issue + `,"body":"It crashes.","assignees":["hubot"],"comments":[{"id":"1","author":"hubot","body":"Same here","created_at":"2026-12-20T10:00:00Z"}]}`,
			"POST " + base + "/7/comments": `{"id":"2","url":"https://github.com/acme/app/issues/7#issuecomment-2"}`,
			"POST " + base + "/7/close":    `{"number":"7","state":"closed","state_reason":"not_planned","url":"u"}`,
			"POST " + base + "/7/reopen":   `{"number":"7","state":"open","state_reason":"reopened","url":"u"}`,
		}[r.Method+" "+r.URL.Path]
		if answer == "" {
			w.WriteHeader(http.StatusNotFound)
			answer = `{"code":"not_found","error":"issue not found on the forge"}`
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	run := func(stdin string, args ...string) (string, error) {
		t.Helper()
		last = ""
		return runCLICmd(t, NewUpstreamCmd(), stdin, append(append([]string{"issues"}, args...), "--server-url", srv.URL)...)
	}

	for _, tc := range []struct {
		stdin, args, called string
		want                []string
	}{
		{"", "list org/app", "GET " + base + " ", []string{"#7", "open", "octocat", "bug,p1", "Crash", "#5", "closed (not_planned)"}},
		{"", "list org/app --state all --limit 2 --cursor 1.4", "GET " + base + "?cursor=1.4&limit=2&state=all ", nil},
		{"", "list org/app --json", "GET " + base + " ", []string{`"next_cursor"`}},
		{"", "get org/app 7", "GET " + base + "/7 ", []string{"#7 Crash", "bug, p1", "hubot", "It crashes.", "--- hubot, 2026-12-20T10:00:00Z\nSame here", "2 newer comments are not shown"}},
		{"", "comment org/app 7 --body Hi", "POST " + base + `/7/comments {"body":"Hi"}`, []string{"commented on #7: https://"}},
		{"From stdin", "comment org/app 7 --body-file -", "POST " + base + `/7/comments {"body":"From stdin"}`, nil},
		{"", "close org/app 7 --reason not-planned --comment No --on-behalf-of lead", "POST " + base + `/7/close {"comment":"No","reason":"not_planned","on_behalf_of":"lead"}`, []string{"#7 closed (not_planned)"}},
		{"", "close org/app 7", "POST " + base + `/7/close {}`, nil},
		{"", "reopen org/app 7 --comment Again", "POST " + base + `/7/reopen {"comment":"Again"}`, []string{"#7 open: u"}},
	} {
		out, err := run(tc.stdin, strings.Fields(tc.args)...)
		if err != nil || last != tc.called {
			t.Errorf("%s: called %q, want %q (%v)", tc.args, last, tc.called, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s lacks %q:\n%s", tc.args, want, out)
			}
		}
	}
	for _, args := range []string{"get org/app x", "get org/app 0", "comment org/app 7", "close org/app 7 --reason duplicate"} {
		if _, err := run("", strings.Fields(args)...); err == nil || last != "" {
			t.Errorf("%s = %v, called %q; want an error without a call", args, err, last)
		}
	}
	if _, err := run("", "get", "org/app", "8"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("unknown issue = %v", err)
	}
}
