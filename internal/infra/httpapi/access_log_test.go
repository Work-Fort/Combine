package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/log/v2"
	"github.com/gorilla/mux"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/domain/lfs"
	"github.com/Work-Fort/Combine/tests/testports"
)

// Every Git and LFS request leaves one line and one count, refused or not.
func TestAccessLogHTTP(t *testing.T) {
	st := openTestStore(t)
	dir := t.TempDir()
	be := backend.New(t.Context(), st, backend.BackendConfig{
		Ports: testports.New(dir), GitRefFormat: domain.RefFormatFiles,
	}, log.New(io.Discard))
	ada, err := st.UpsertIdentity(t.Context(), "id-ada", "ada", "Ada", domain.IdentityTypeUser)
	if err != nil {
		t.Fatal(err)
	}
	key, prefix, hash, err := domain.GenerateAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAPIKey(t.Context(), &domain.APIKey{IdentityID: ada.ID, Name: "k", KeyPrefix: prefix, KeyHash: hash}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.CreateRepository(t.Context(), "secret", ada, domain.RepoOptions{Private: true}); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.DataPath = dir
	cfg.LFS.Enabled = true
	cfg.SSH.KeyPath = filepath.Join(dir, "host")
	var out bytes.Buffer
	logger := log.New(&out)
	logger.SetFormatter(log.JSONFormatter)
	router := mux.NewRouter()
	GitController(log.WithContext(t.Context(), logger), router)

	const content = "some content"
	p, err := domain.GenerateLFSPointer(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	missing := strings.Repeat("0", 64)
	object := "/secret.git/info/lfs/objects/basic/"
	batch := func(op string, oids ...string) string {
		req := lfs.BatchRequest{Operation: op}
		for _, oid := range oids {
			req.Objects = append(req.Objects, lfs.Pointer{Oid: oid, Size: p.Size})
		}
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}

	for _, c := range []struct {
		name, user, method, path, body string
		operation, result              string
		objects                        any
		refused                        []any
	}{
		{"fetch", "ada", "GET", "/secret.git/info/refs?service=git-upload-pack", "", "fetch-refs", "ok", nil, nil},
		{"push", "ada", "GET", "/secret.git/info/refs?service=git-receive-pack", "", "push-refs", "ok", nil, nil},
		{"fetch pack", "ada", "POST", "/secret.git/git-upload-pack", "0000", "fetch", "ok", nil, nil},
		{"broken request", "ada", "POST", "/secret.git/git-upload-pack", "no packet", "fetch", "error", nil, nil},
		{"dumb fetch", "ada", "GET", "/secret.git/HEAD", "", "read-file", "ok", nil, nil},
		{"anonymous fetch", "", "GET", "/secret.git/info/refs?service=git-upload-pack", "", "fetch-refs", "refused", nil, nil},
		{"anonymous push", "", "POST", "/secret.git/git-receive-pack", "", "push", "refused", nil, nil},
		{"upload", "ada", "PUT", object + p.Oid, content, "lfs-upload", "ok", 1., nil},
		{"wrong upload", "ada", "PUT", object + missing, content, "lfs-upload", "refused", 1., []any{missing}},
		{"download", "ada", "GET", object + p.Oid, "", "lfs-download", "ok", 1., nil},
		{"missing object", "ada", "GET", object + missing, "", "lfs-download", "refused", 1., []any{missing}},
		{"path as ID", "ada", "GET", object + "secret", "", "lfs-download", "refused", 1., []any{"secret"}},
		{"path to verify", "ada", "POST", object + "verify", `{"oid":"../../x","size":1}`, "lfs-verify", "refused", 1., []any{"../../x"}},
		{"anonymous download", "", "GET", object + p.Oid, "", "lfs-download", "refused", nil, nil},
		{"batch", "ada", "POST", "/secret.git/info/lfs/objects/batch", batch("download", p.Oid, "../../x"), "lfs-batch-download", "ok", 2., []any{"../../x"}},
		{"upload batch", "ada", "POST", "/secret.git/info/lfs/objects/batch", batch("upload", "../../x"), "lfs-batch-upload", "refused", 1., []any{"../../x"}},
		{"anonymous batch", "", "POST", "/secret.git/info/lfs/objects/batch", batch("download", p.Oid), "lfs-batch", "refused", nil, nil},
		{"list locks", "ada", "GET", "/secret.git/info/lfs/locks", "", "lfs-list-locks", "ok", nil, nil},
		{"lock", "ada", "POST", "/secret.git/info/lfs/locks", `{"path":"a"}`, "lfs-lock", "ok", nil, nil},
		{"unlock", "ada", "POST", "/secret.git/info/lfs/locks/99/unlock", `{}`, "lfs-unlock", "refused", nil, nil},
	} {
		labels := map[string]string{"transport": "http", "operation": c.operation, "result": c.result}
		before := counter(t, "combine_access_operations_total", labels)
		out.Reset()

		ctx := log.WithContext(config.WithContext(t.Context(), cfg), log.New(io.Discard))
		ctx = WithHTTPAuthContext(backend.WithContext(domain.WithStoreContext(ctx, st), be), NewHTTPAuth(HTTPAuthOptions{Store: st}))
		r := httptest.NewRequestWithContext(ctx, c.method, c.path, strings.NewReader(c.body))
		r.RemoteAddr = "192.0.2.7:4242"
		switch {
		case strings.HasSuffix(c.path, "-pack") && c.method == "POST":
			r.Header.Set("Content-Type", "application/x-"+c.path[strings.LastIndex(c.path, "/")+1:]+"-request")
		case c.method == "PUT":
			r.Header.Set("Content-Type", "application/octet-stream")
		default:
			r.Header.Set("Content-Type", lfs.MediaType)
			r.Header.Set("Accept", lfs.MediaType)
		}
		if c.user != "" {
			r.SetBasicAuth("x", key)
		}
		w := httptest.NewRecorder()
		aborted := func() (aborted bool) {
			defer func() {
				if err := recover(); err != nil {
					if err != http.ErrAbortHandler {
						panic(err)
					}
					aborted = true
				}
			}()
			router.ServeHTTP(w, r)
			return false
		}()
		if want := c.result == "error"; aborted != want {
			t.Errorf("%s: aborted = %v, want %v", c.name, aborted, want)
		}

		var line map[string]any
		if err := json.Unmarshal(out.Bytes(), &line); err != nil {
			t.Errorf("%s: %d, want one line: %q", c.name, w.Code, out.String())
			continue
		}
		want := map[string]any{
			"user": c.user, "repo": "secret", "operation": c.operation, "result": c.result,
			"transport": "http", "client": "192.0.2.7:4242", "objects": c.objects,
		}
		for k, v := range want {
			if line[k] != v {
				t.Errorf("%s: status %d, %s = %v, want %v", c.name, w.Code, k, line[k], v)
			}
		}
		if got, _ := line["refused_ids"].([]any); fmt.Sprint(got) != fmt.Sprint(c.refused) {
			t.Errorf("%s: refused %v, want %v", c.name, got, c.refused)
		}
		if strings.Contains(out.String(), key) || strings.Contains(out.String(), content) {
			t.Errorf("%s: the line has a key or content: %s", c.name, out.String())
		}
		if got := counter(t, "combine_access_operations_total", labels); got != before+1 {
			t.Errorf("%s: counted %v times", c.name, got-before)
		}
	}
}

// counter returns the value of a registered counter, 0 if it has not been used.
func counter(t *testing.T, name string, labels map[string]string) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			matches := len(m.GetLabel()) == len(labels)
			for _, l := range m.GetLabel() {
				matches = matches && labels[l.GetName()] == l.GetValue()
			}
			if matches {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}
