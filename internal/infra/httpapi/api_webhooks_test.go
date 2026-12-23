package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"charm.land/log/v2"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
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
		return expect(want, "POST", hooks, fmt.Sprintf(`{"url":"https://8.8.8.8/%s","events":["push"]%s}`, url, extra))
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
		if w["url"] == "https://8.8.8.8/standard" {
			want = "standard"
		}
		if w["format"] != want {
			t.Errorf("listed webhook = %v, want format %s", w, want)
		}
	}
}

// resolveHosts answers DNS lookups from hosts. Other names do not exist.
func resolveHosts(t *testing.T, hosts map[string][4]byte) {
	t.Helper()
	pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || len(m.Questions) != 1 {
				continue
			}
			m.Response, m.Additionals = true, nil
			q := m.Questions[0]
			ip, ok := hosts[strings.TrimSuffix(q.Name.String(), ".")]
			if !ok {
				m.RCode = dnsmessage.RCodeNameError
			} else if q.Type == dnsmessage.TypeA {
				m.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, Type: q.Type},
					Body:   &dnsmessage.AResource{A: ip},
				}}
			}
			if out, err := m.Pack(); err == nil {
				_, _ = pc.WriteTo(out, from)
			}
		}
	}()
	old := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
	t.Cleanup(func() {
		net.DefaultResolver = old
		_ = pc.Close()
	})
}

func TestWebhookAPI_RefusesBadURLs(t *testing.T) {
	const (
		listed   = "flow.example.invalid"
		unlisted = "hooks.example.invalid"
	)
	resolveHosts(t, map[string][4]byte{listed: {10, 0, 0, 1}, unlisted: {10, 0, 0, 2}})

	cfg := config.DefaultConfig()
	cfg.Webhook.InternalHosts = []string{listed}
	st := openTestStore(t)
	router := newPolicyRouterWithConfig(t, cfg, st, policy.Bootstrap{Admins: []string{"root"}}, backend.BackendConfig{}, log.Default())
	call := func(want int, method, path, body string) string {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer root")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s %s = %d, want %d: %s", method, path, body, w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	call(201, "POST", "/repos", `{"name":"hooked"}`)
	const hooks = "/repos/hooked/webhooks"
	const good = "https://" + listed + "/hook"
	var created struct {
		ID  int64  `json:"id"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal([]byte(call(201, "POST", hooks, `{"url":"`+good+`","events":["push"]}`)), &created); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("%s/%d", hooks, created.ID)

	for _, c := range []struct{ name, url, want string }{
		{"loopback", "http://127.0.0.1:8080/hook", webhook.ErrPrivateIP.Error()},
		{"localhost", "http://localhost/hook", webhook.ErrPrivateIP.Error()},
		{"metadata IP", "http://169.254.169.254/latest/meta-data/", webhook.ErrPrivateIP.Error()},
		{"unlisted host on a private IP", "https://" + unlisted + "/hook", webhook.ErrPrivateIP.Error()},
		{"plain http to a listed host", "http://" + listed + "/hook", webhook.ErrInternalScheme.Error()},
		{"other scheme", "ftp://8.8.8.8/hook", webhook.ErrInvalidScheme.Error()},
		{"unknown host", "https://gone.example.invalid/hook", `invalid webhook URL: cannot resolve hostname "gone.example.invalid"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, resp := range []string{
				call(400, "POST", hooks, `{"url":"`+c.url+`","events":["push"]}`),
				call(400, "PATCH", path, `{"url":"`+c.url+`"}`),
			} {
				var e struct {
					Error string `json:"error"`
				}
				if err := json.Unmarshal([]byte(resp), &e); err != nil || e.Error != c.want {
					t.Errorf("error = %q (%v), want %q", e.Error, err, c.want)
				}
			}
		})
	}
	call(400, "PATCH", path, `{"url":""}`)

	// Nothing was saved.
	var list []struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal([]byte(call(200, "GET", hooks, "")), &list); err != nil || len(list) != 1 || list[0].URL != good {
		t.Errorf("webhooks = %v (%v), want only %s", list, err, good)
	}

	// A webhook saved with a bad URL before this check can still be turned off.
	repo, err := st.GetRepoByName(t.Context(), "hooked")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateWebhookByID(t.Context(), repo.ID, created.ID, "http://127.0.0.1/old", 0, "legacy", true); err != nil {
		t.Fatal(err)
	}
	call(200, "PATCH", path, `{"active":false}`)
}
