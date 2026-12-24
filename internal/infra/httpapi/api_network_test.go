package web

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"net/http/httptest"
	"strings"
	"testing"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func TestNetworkAPI(t *testing.T) {
	const secret = "hunter2-value"
	const rules = `{"combine": [
		{"repo": "*", "principals": ["kazw"], "capabilities": ["policy:admin"]},
		{"repo": "*", "principals": ["ops"], "capabilities": ["policy:read", "policy:onboard", "repo:admin", "agent-key:manage"]}
	]}`
	var logs bytes.Buffer
	st := openTestStore(t)
	boot := policy.Bootstrap{Admins: []string{"root"}}
	call := newPolicyAPIWith(t, st, boot, backend.BackendConfig{LocalMode: true}, log.NewWithOptions(&logs, log.Options{Level: log.DebugLevel}))
	expect := func(want int, user, method, body string) string {
		t.Helper()
		got, resp := call(user, method, "/network", body)
		if got != want {
			t.Errorf("%s %s = %d, want %d: %s", user, method, got, want, resp)
		}
		if strings.Contains(resp, secret) {
			t.Errorf("%s %s repeats the password: %s", user, method, resp)
		}
		return strings.TrimSpace(resp)
	}
	if got, resp := call("root", "PUT", "/policy", rules); got != 200 {
		t.Fatalf("policy = %d: %s", got, resp)
	}

	for _, user := range []string{"ops", "bot", "scoped"} {
		expect(403, user, "GET", "")
		expect(403, user, "PUT", `{"https_proxy":"http://evil"}`)
	}
	const empty = `{"http_proxy":"","http_proxy_has_credentials":false,"https_proxy":"","https_proxy_has_credentials":false,"no_proxy":"","ca_bundle":""}`
	if got := expect(200, "kazw", "GET", ""); got != empty {
		t.Errorf("never saved = %s", got)
	}

	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	cert := strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	body, err := json.Marshal(map[string]string{
		"http_proxy": "http://proxy:3128", "https_proxy": "http://bob:" + secret + "@proxy:3128", "no_proxy": "corp.example", "ca_bundle": cert,
	})
	if err != nil {
		t.Fatal(err)
	}
	saved := expect(200, "kazw", "PUT", string(body))
	var got combinev1.UpstreamNetworkSettings
	if err := wire.Unmarshal([]byte(saved), &got); err != nil || !proto.Equal(&got, &combinev1.UpstreamNetworkSettings{
		HttpProxy: "http://proxy:3128", HttpsProxy: "http://proxy:3128", HttpsProxyHasCredentials: true, NoProxy: "corp.example", CaBundle: cert,
	}) {
		t.Errorf("saved = %s, %v", saved, err)
	}
	if again := expect(200, "kazw", "GET", ""); again != saved {
		t.Errorf("GET = %s, want %s", again, saved)
	}

	for _, bad := range []string{
		"", "null", "[]", "nope", `{"https_proxy":1}`, `{"proxy":"http://` + secret + `"}`, `{} {}`,
		`{"https_proxy":"` + secret + `"}`, `{"https_proxy":"http://b:` + secret + `@proxy/path"}`, `{"ca_bundle":"` + secret + `"}`,
		`{"no_proxy":"` + strings.Repeat("a", maxNetworkBody) + `"}`,
	} {
		expect(400, "kazw", "PUT", bad)
	}
	if again := expect(200, "kazw", "GET", ""); again != saved {
		t.Errorf("a refused change was applied: %s", again)
	}

	// Sending a GET result back works, but drops the password.
	if got := expect(200, "kazw", "PUT", saved); !strings.Contains(got, `"https_proxy_has_credentials":false`) {
		t.Errorf("sent back = %s", got)
	}
	// A missing field clears it.
	if got := expect(200, "kazw", "PUT", `{}`); got != empty {
		t.Errorf("cleared = %s", got)
	}
	if strings.Contains(logs.String(), secret) {
		t.Errorf("logged the password: %s", logs.String())
	}

	// Without local mode there is nothing to see.
	call = newPolicyAPIWith(t, st, boot, backend.BackendConfig{}, log.Default())
	expect(404, "kazw", "GET", "")
	expect(404, "kazw", "PUT", `{}`)
	expect(404, "bot", "GET", "")
}
