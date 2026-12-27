package hive

import (
	"io"
	"net/http"
	"testing"
)

func TestFetchBundles(t *testing.T) {
	status, path := http.StatusForbidden, ""
	teams, _, _ := newHive(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "the bundles")
	})
	if _, err := teams.client.FetchBundles(t.Context()); err == nil {
		t.Error("accepted a 403")
	}
	status = http.StatusOK
	if body, err := teams.client.FetchBundles(t.Context()); err != nil || string(body) != "the bundles" {
		t.Errorf("bundles = %q, %v", body, err)
	}
	if path != "/v1/policy/shared/bundles" {
		t.Errorf("path = %q", path)
	}
}
