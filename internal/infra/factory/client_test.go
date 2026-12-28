package factory

import (
	"encoding/pem"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// fake is a Factory with fixed answers by path. Anything else is a 404.
type fake struct {
	mu      sync.Mutex
	answers map[string]string
	status  map[string]int
	asked   []string
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")
	f.asked = append(f.asked, path)
	if r.Header.Get("Authorization") != "Bearer ann" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if s := f.status[path]; s != 0 {
		w.Header().Set("Location", "/api/v1/namespaces")
		w.WriteHeader(s)
	}
	body, ok := f.answers[path]
	if !ok && f.status[path] == 0 {
		w.WriteHeader(http.StatusNotFound)
	}
	_, _ = io.WriteString(w, body)
}

func repository(factory, namespace, id string) string {
	return `{"factory_id":"` + factory + `","namespace_id":"` + namespace + `","image_repo_id":"` + id + `","name":"app","full_name":"team/app"}`
}

func start(t *testing.T, fakes map[string]*fake) *Client {
	t.Helper()
	cfg := Config{Factories: map[string]string{}, CACertFile: filepath.Join(t.TempDir(), "ca.pem")}
	var ca []byte
	for id, f := range fakes {
		srv := httptest.NewUnstartedServer(f)
		srv.Config.ErrorLog = log.New(io.Discard, "", 0)
		srv.StartTLS()
		t.Cleanup(srv.Close)
		cfg.Factories[id] = srv.URL
		ca = append(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})...)
	}
	if err := os.WriteFile(cfg.CACertFile, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func to(factory, namespace, id string) domain.ImageTarget {
	return domain.ImageTarget{FactoryID: factory, NamespaceID: namespace, ImageRepoID: id}
}

func TestReadable(t *testing.T) {
	one := &fake{status: map[string]int{}, answers: map[string]string{
		// n1 as a whole; of n2 only a repository, so it comes without created_at.
		"/namespaces":      `{"factory_id":"f1","namespaces":[{"factory_id":"f1","namespace_id":"n1","created_at":"2026-01-01T00:00:00Z"},{"factory_id":"f1","namespace_id":"n2"}]}`,
		"/repositories/i1": repository("f1", "n1", "i1"),
		"/repositories/i2": repository("f1", "n2", "i2"),
	}}
	two := &fake{status: map[string]int{}, answers: map[string]string{"/namespaces": `{"factory_id":"f2"}`}}
	c := start(t, map[string]*fake{"f1": one, "f2": two})
	ann := domain.NewRegistryCredential("ann")
	all := []domain.ImageTarget{
		to("f1", "n1", "i1"), to("f1", "n2", "i2"),
		to("f1", "n1", "deleted"), to("f1", "n2", "deleted-or-hidden"),
		to("f2", "n1", "i1"), to("f3", "n1", "i1"),
	}
	want := []domain.ImageTarget{all[0], all[1], all[2]}
	if got, err := c.Readable(t.Context(), ann, all); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("readable = %v, %v; want %v", got, err, want)
	}

	one.asked, two.asked = nil, nil
	if got, err := c.Readable(t.Context(), domain.RegistryCredential{}, all); err != nil || got != nil || one.asked != nil || two.asked != nil {
		t.Errorf("without a token = %v, %v; asked %v %v", got, err, one.asked, two.asked)
	}
	if got, err := c.Readable(t.Context(), domain.NewRegistryCredential("eve"), all); err != nil || got != nil {
		t.Errorf("unknown caller = %v, %v", got, err)
	}

	// The IDs of a repository that was created again don't fit the record.
	one.answers["/repositories/i1"] = repository("f1", "n9", "i1")
	if got, err := c.Readable(t.Context(), ann, all[:1]); err == nil {
		t.Errorf("another repository = %v", got)
	}
	one.answers["/repositories/i1"] = repository("f1", "n1", "i1")

	// Any Factory that can't be asked fails the call, also without a target there.
	for path, status := range map[string]int{"/namespaces": 503, "/repositories/i1": 500} {
		one.status[path] = status
		if got, err := c.Readable(t.Context(), ann, all); err == nil {
			t.Errorf("%s down = %v", path, got)
		}
		delete(one.status, path)
	}
	two.status["/namespaces"] = 503
	for _, targets := range [][]domain.ImageTarget{nil, all[:1]} {
		if got, err := c.Readable(t.Context(), ann, targets); err == nil {
			t.Errorf("the other Factory down = %v", got)
		}
	}
	two.status, two.answers["/namespaces"] = nil, `{"factory_id":"f9"}`
	if got, err := c.Readable(t.Context(), ann, all); err == nil {
		t.Errorf("another Factory at the address = %v", got)
	}
}

func TestImages(t *testing.T) {
	target := to("f1", "n1", "i1")
	manifest := `{"factory_id":"f1","namespace_id":"n1","image_repo_id":"i1","full_name":"team/app","digest":"sha256:a","media_type":"m","size_bytes":"5000000000",
		"pushed_at":"2026-01-01T00:00:00Z","pull_ref":"r/team/app@sha256:a","tags":[{"name":"v1","pull_ref":"r/team/app:v1","protected":true}],
		"platforms":[{"digest":"sha256:b","os":"linux","architecture":"arm64","variant":"v8","size_bytes":"7"}],"client_metadata":{"labels":{"k":"v"}}}`
	f := &fake{status: map[string]int{}, answers: map[string]string{
		"/repositories/i1/images":          `{"factory_id":"f1","registry_origin":"r","next_page_token":"n","images":[` + manifest + `]}`,
		"/repositories/i1/images/sha256:a": manifest,
	}}
	c := start(t, map[string]*fake{"f1": f})
	ann := domain.NewRegistryCredential("ann")

	i, err := c.Image(t.Context(), ann, target, "sha256:a")
	if err != nil {
		t.Fatal(err)
	}
	if i.Target != target || i.SizeBytes != 5000000000 || !i.Tags[0].Protected || i.Platforms[0].Variant != "v8" || i.Claims.Labels["k"] != "v" || i.PullRef != "r/team/app@sha256:a" {
		t.Errorf("image = %+v", i)
	}
	if _, err := c.Image(t.Context(), ann, target, "sha256:x"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown image = %v", err)
	}
	if _, err := c.Image(t.Context(), ann, to("f9", "n1", "i1"), "sha256:a"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown Factory = %v", err)
	}
	if p, err := c.Images(t.Context(), ann, target, 20, ""); err != nil || len(p.Images) != 1 || p.NextPageToken != "n" || p.RegistryOrigin != "r" {
		t.Errorf("page = %+v, %v", p, err)
	}
	if p, err := c.Images(t.Context(), ann, to("f1", "n2", "i1"), 20, ""); err == nil {
		t.Errorf("images of another repository = %+v", p)
	}
	f.status["/repositories/i1/images"], f.answers["/repositories/i1/images"] = 400, `{"field":"page_token"}`
	if _, err := c.Images(t.Context(), ann, target, 20, "x"); !errors.Is(err, domain.ErrPageToken) {
		t.Errorf("wrong token = %v", err)
	}

	// A redirect is an error, and the token goes nowhere else.
	f.status["/repositories/i1/images"], f.asked = 302, nil
	if _, err := c.Images(t.Context(), ann, target, 20, ""); err == nil || len(f.asked) != 1 {
		t.Errorf("redirect = %v, asked %v", err, f.asked)
	}
}

func TestNewNeedsHTTPS(t *testing.T) {
	for _, u := range []string{"http://factory.example.test", "https://", "https://u:p@factory.example.test", "factory.example.test"} {
		if _, err := New(Config{Factories: map[string]string{"f1": u}}); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
}
