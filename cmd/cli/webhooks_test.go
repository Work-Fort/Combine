package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebhooksRedeliverCLI(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	var uri, answer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uri = r.Method + " " + r.RequestURI
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	run := func(args ...string) (string, error) {
		t.Helper()
		uri = ""
		return runCLICmd(t, NewWebhooksCmd(), "", append([]string{"redeliver", "--server-url", srv.URL, "org/app"}, args...)...)
	}

	answer = `{"delivery_id":"new","success":true,"response_status":202}`
	out, err := run("3", "old")
	if err != nil || out != "sent as delivery new: the receiver answered 202\n" {
		t.Errorf("output = %q, %v", out, err)
	}
	if want := "POST /api/v1/repos/org/app/webhooks/3/deliveries/old/redeliver"; uri != want {
		t.Errorf("request = %s, want %s", uri, want)
	}
	answer = `{"delivery_id":"new","success":false,"response_status":500}`
	if _, err = run("3", "old"); err == nil || !strings.Contains(err.Error(), "answered 500") {
		t.Errorf("failed redelivery: err = %v", err)
	}
	if out, err = run("3", "old", "--json"); err == nil || !strings.Contains(out, `"success": false`) {
		t.Errorf("failed redelivery as JSON = %q, %v", out, err)
	}

	answer = `{"sent":2,"skipped":1,"failed":0,"remaining":4}`
	out, err = run("3", "--failed", "--since", "2026-12-23T15:54:00+01:00")
	if err != nil || out != "sent 2, skipped 1 (already sent again), failed 0, remaining 4\n" {
		t.Errorf("output = %q, %v", out, err)
	}
	if want := "POST /api/v1/repos/org/app/webhooks/3/deliveries/redeliver?failed=true&since=2026-12-23T15%3A54%3A00%2B01%3A00"; uri != want {
		t.Errorf("request = %s, want %s", uri, want)
	}
	answer = `{"sent":0,"skipped":0,"failed":2,"remaining":0}`
	if out, err = run("3", "--failed", "--since", "2026-12-23T15:54:00Z"); err == nil || !strings.Contains(out, "failed 2") {
		t.Errorf("failed again = %q, %v", out, err)
	}

	for _, args := range [][]string{
		{"3"},
		{"x", "old"},
		{"3", "--failed"},
		{"3", "--since", "2026-12-23T15:54:00Z"},
		{"3", "old", "--since", "2026-12-23T15:54:00Z"},
		{"3", "old", "--failed", "--since", "2026-12-23T15:54:00Z"},
		{"3", "--failed", "--since", "yesterday"},
	} {
		if _, err := run(args...); err == nil || uri != "" {
			t.Errorf("%v: err = %v, request %q; want an error and no request", args, err, uri)
		}
	}
}
