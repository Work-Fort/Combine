package web

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestWebhookAPI_Format(t *testing.T) {
	call := newPolicyAPI(t, []string{"root"})
	expect := func(want int, method, path, body string) map[string]any {
		t.Helper()
		got, resp := call("root", method, path, body)
		if got != want {
			t.Fatalf("%s %s %s = %d, want %d: %s", method, path, body, got, want, resp)
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(resp), &m) // lists are checked separately
		return m
	}
	expect(201, "POST", "/repos", `{"name":"hooked"}`)
	const hooks = "/repos/hooked/webhooks"
	create := func(want int, url, extra string) map[string]any {
		t.Helper()
		return expect(want, "POST", hooks, fmt.Sprintf(`{"url":"https://example.com/%s","events":["push"]%s}`, url, extra))
	}

	if w := create(201, "default", ""); w["format"] != "legacy" {
		t.Errorf("default format = %v, want legacy", w["format"])
	}
	if w := create(201, "form", `,"content_type":"form"`); w["format"] != "legacy" || w["content_type"] != "form" {
		t.Errorf("form webhook = %v", w)
	}
	create(400, "x", `,"format":"standard","content_type":"form"`)
	create(400, "x", `,"format":"xml"`)
	create(400, "x", `,"format":""`)

	w := create(201, "standard", `,"format":"standard"`)
	if w["format"] != "standard" || w["content_type"] != "json" {
		t.Errorf("standard webhook = %v", w)
	}
	path := fmt.Sprintf("%s/%v", hooks, w["id"])
	check := func(got map[string]any, format string) {
		t.Helper()
		if got["format"] != format {
			t.Errorf("format = %v, want %s", got["format"], format)
		}
		if got := expect(200, "GET", path, ""); got["format"] != format {
			t.Errorf("stored format = %v, want %s", got["format"], format)
		}
	}
	// Leaving format out keeps it.
	check(expect(200, "PATCH", path, `{"active":false}`), "standard")
	expect(400, "PATCH", path, `{"content_type":"form"}`)
	expect(400, "PATCH", path, `{"format":"xml"}`)
	check(expect(200, "PATCH", path, `{"format":"legacy","content_type":"form"}`), "legacy")
	expect(400, "PATCH", path, `{"format":"standard"}`)
	check(expect(200, "PATCH", path, `{"format":"standard","content_type":"json"}`), "standard")

	code, resp := call("root", "GET", hooks, "")
	var list []map[string]any
	if err := json.Unmarshal([]byte(resp), &list); code != 200 || err != nil || len(list) != 3 {
		t.Fatalf("list = %d %s (%v)", code, resp, err)
	}
	for _, w := range list {
		want := "legacy"
		if w["url"] == "https://example.com/standard" {
			want = "standard"
		}
		if w["format"] != want {
			t.Errorf("listed webhook = %v, want format %s", w, want)
		}
	}
}
