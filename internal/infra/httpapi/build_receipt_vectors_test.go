package web

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	stdlog "log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/receipts"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/factory"
	"github.com/Work-Fort/Combine/internal/infra/nexus"
)

// unavailable is the value of a state that can't be read.
const unavailable = "unavailable"

// listOrDown is a list, or the word "unavailable".
type listOrDown struct {
	list []string
	down bool
}

func (l *listOrDown) UnmarshalJSON(b []byte) error {
	var word string
	if json.Unmarshal(b, &word) == nil {
		if word != unavailable {
			return fmt.Errorf("unknown state %q", word)
		}
		l.down = true
		return nil
	}
	return json.Unmarshal(b, &l.list)
}

type receiptCallVector struct {
	Caller        string            `json:"caller"`
	CombineGrants []string          `json:"combine_grants"`
	FactoryGrants listOrDown        `json:"factory_grants"`
	Route         string            `json:"route"`
	Repo          string            `json:"repo"`
	ReceiptID     string            `json:"receipt_id"`
	CommitSHA     string            `json:"commit_sha"`
	PageSize      int               `json:"page_size"`
	PageToken     string            `json:"page_token"`
	Request       json.RawMessage   `json:"request"`
	Now           time.Time         `json:"now"`
	NexusJob      string            `json:"nexus_job"`
	FactoryImages listOrDown        `json:"factory_images"`
	Deleted       []string          `json:"deleted_image_repositories"`
	Repositories  map[string]string `json:"repositories"`
	// Authorities is nil if they are those of the world.
	Authorities map[string]string `json:"nexus_authorities"`
	Status      int               `json:"status"`
	Body        map[string]any    `json:"body"`
}

type receiptVectors struct {
	Requests []struct {
		ID    string          `json:"id"`
		Body  json.RawMessage `json:"body"`
		Field string          `json:"field"`
	} `json:"requests"`
	Errors []struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body"`
	} `json:"errors"`
	World struct {
		Repositories map[string]string `json:"repositories"`
		Authorities  map[string]string `json:"nexus_authorities"`
		Dispatches   []struct {
			RepoID           string  `json:"repo_id"`
			NexusAuthority   string  `json:"nexus_authority"`
			BuildJobID       string  `json:"build_job_id"`
			Attempts         []int32 `json:"attempts"`
			OutputKey        string  `json:"output_key"`
			CommitSHA        string  `json:"commit_sha"`
			WorkflowRef      string  `json:"workflow_ref"`
			WorkflowRevision string  `json:"workflow_revision"`
			BuilderIdentity  string  `json:"builder_identity"`
			FactoryID        string  `json:"factory_id"`
			NamespaceID      string  `json:"namespace_id"`
			ImageRepoID      string  `json:"image_repo_id"`
		} `json:"dispatches"`
		Jobs   map[string]json.RawMessage `json:"jobs"`
		Images map[string]json.RawMessage `json:"images"`
	} `json:"world"`
	Sequences []struct {
		ID    string              `json:"id"`
		Calls []receiptCallVector `json:"calls"`
	} `json:"sequences"`
	SameAnswer [][2]string `json:"same_answer"`
}

func readReceiptVectors(t *testing.T) *receiptVectors {
	t.Helper()
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatalf("find Proto: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "build_receipts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v receiptVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

// receiptWorld has servers for the Nexus and Factory instances of the vectors, in the
// state of call. Calls run one after another.
type receiptWorld struct {
	*testing.T
	vectors *receiptVectors
	// call is atomic because the handler of a cancelled request can outlive its call.
	call atomic.Pointer[receiptCallVector]
	dir  string
	// servers has the URL of each Nexus by the identity that it proves.
	servers   map[string]string
	factories *factory.Client
}

func (w *receiptWorld) serve(h http.HandlerFunc, cert *tls.Certificate) *httptest.Server {
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ErrorLog = stdlog.New(io.Discard, "", 0)
	if cert != nil {
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{*cert}, ClientAuth: tls.RequireAnyClientCert}
	}
	srv.StartTLS()
	w.Cleanup(srv.Close)
	return srv
}

// cert writes a certificate and key for name to files.
func (w *receiptWorld) cert(name string) (certFile, keyFile string) {
	w.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		w.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		w.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		w.Fatal(err)
	}
	certFile, keyFile = filepath.Join(w.dir, name+".crt"), filepath.Join(w.dir, name+".key")
	w.write(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	w.write(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	return certFile, keyFile
}

func (w *receiptWorld) write(path string, data []byte) {
	w.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		w.Fatal(err)
	}
}

func newReceiptWorld(t *testing.T) *receiptWorld {
	t.Helper()
	w := &receiptWorld{T: t, vectors: readReceiptVectors(t), dir: t.TempDir(), servers: map[string]string{}}
	w.cert("combine")
	var ca []byte
	for _, id := range []string{"nx_01", "nx_02"} {
		certFile, keyFile := w.cert(id)
		pair, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			t.Fatal(err)
		}
		w.servers[id] = w.serve(w.nexus, &pair).URL
		b, err := os.ReadFile(certFile)
		if err != nil {
			t.Fatal(err)
		}
		ca = append(ca, b...)
	}
	w.write(filepath.Join(w.dir, "nexus-ca.pem"), ca)

	instances := map[string]string{}
	ca = nil
	for _, id := range []string{"fac_01", "fac_02"} {
		srv := w.serve(func(rw http.ResponseWriter, r *http.Request) { w.factory(rw, r, id) }, nil)
		instances[id] = srv.URL
		ca = append(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})...)
	}
	w.write(filepath.Join(w.dir, "factory-ca.pem"), ca)
	var err error
	if w.factories, err = factory.New(factory.Config{Factories: instances, CACertFile: filepath.Join(w.dir, "factory-ca.pem")}); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *receiptWorld) nexus(rw http.ResponseWriter, _ *http.Request) {
	c := w.call.Load()
	switch job, ok := w.vectors.World.Jobs[c.NexusJob]; {
	case c.NexusJob == unavailable:
		rw.WriteHeader(http.StatusServiceUnavailable)
	case !ok:
		rw.WriteHeader(http.StatusNotFound)
	default:
		_, _ = rw.Write(job)
	}
}

// factory answers as the Factory with this ID does for the grants of the caller.
func (w *receiptWorld) factory(rw http.ResponseWriter, r *http.Request, id string) {
	c := w.call.Load()
	if r.Header.Get("Authorization") != "Bearer "+c.Caller {
		rw.WriteHeader(http.StatusUnauthorized)
		return
	}
	if c.FactoryGrants.down {
		rw.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	namespaces := map[string]string{} // of the image repositories
	for _, d := range w.vectors.World.Dispatches {
		if d.FactoryID == id && !slices.Contains(c.Deleted, id+"/"+d.ImageRepoID) {
			namespaces[d.ImageRepoID] = d.NamespaceID
		}
	}
	granted := func(kind, what string) bool {
		return slices.Contains(c.FactoryGrants.list, kind+":"+id+"/"+what)
	}
	answer := func(v any) { _ = json.NewEncoder(rw).Encode(v) }

	path := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/"), "/")
	if path[0] == "namespaces" {
		var list []map[string]string
		for _, n := range []string{"ns_7", "ns_8"} {
			entry := map[string]string{"factory_id": id, "namespace_id": n}
			show := granted("namespace", n)
			if show {
				entry["created_at"] = "2026-01-01T00:00:00Z"
			}
			for repo, of := range namespaces {
				show = show || of == n && granted("repository", repo)
			}
			if show {
				list = append(list, entry)
			}
		}
		answer(map[string]any{"factory_id": id, "namespaces": list})
		return
	}
	repo := path[1]
	namespace, exists := namespaces[repo]
	if !exists || !granted("repository", repo) && !granted("namespace", namespace) {
		rw.WriteHeader(http.StatusNotFound)
		return
	}
	if len(path) == 2 {
		answer(map[string]string{"factory_id": id, "namespace_id": namespace, "image_repo_id": repo})
		return
	}
	if c.FactoryImages.down {
		rw.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	for _, name := range c.FactoryImages.list {
		var image struct {
			Repo   string `json:"image_repo_id"`
			Digest string `json:"digest"`
		}
		raw := w.vectors.World.Images[name]
		if json.Unmarshal(raw, &image) == nil && image.Repo == repo && image.Digest == path[3] {
			_, _ = rw.Write(raw)
			return
		}
	}
	rw.WriteHeader(http.StatusNotFound)
}

// callerToken signs in the bearer as the person with this ID.
type callerToken struct{}

func (callerToken) Validate(_ context.Context, token string) (domain.Caller, error) {
	id := strings.TrimPrefix(token, "user:")
	return domain.Caller{
		Subject: id, Username: id, AuthMethod: domain.AuthMethodOIDC, Type: domain.IdentityTypeUser,
		Principal: domain.Principal{Kind: domain.PrincipalUser, ID: id},
	}, nil
}

// receiptSequence is a Combine without any receipt.
type receiptSequence struct {
	*testing.T
	w  *receiptWorld
	st domain.Store
	// ids has the ID here of each repository of the vectors.
	ids      map[string]int64
	names    map[string]string
	revision int64
	// tokens has the page token here for each of the vectors.
	tokens map[string]string
}

func newReceiptSequence(t *testing.T, w *receiptWorld) *receiptSequence {
	t.Helper()
	s := &receiptSequence{T: t, w: w, st: openTestStore(t), ids: map[string]int64{}, names: map[string]string{}, tokens: map[string]string{}}
	s.repositories(w.vectors.World.Repositories)
	service := receipts.New(receipts.Config{Store: s.st})
	for _, d := range w.vectors.World.Dispatches {
		if err := service.RecordDispatch(t.Context(), domain.BuildDispatch{
			RepoID: s.ids[d.RepoID], NexusAuthority: d.NexusAuthority, BuildJobID: d.BuildJobID, OutputKey: d.OutputKey, Attempts: d.Attempts,
			CommitSHA: d.CommitSHA, WorkflowRef: d.WorkflowRef, WorkflowRevision: d.WorkflowRevision, BuilderIdentity: d.BuilderIdentity,
			Target: domain.ImageTarget{FactoryID: d.FactoryID, NamespaceID: d.NamespaceID, ImageRepoID: d.ImageRepoID},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// repositories deletes, renames and creates repositories until there are those of want,
// which has their IDs by name.
func (s *receiptSequence) repositories(want map[string]string) {
	s.Helper()
	byID := map[string]string{}
	for name, id := range want {
		byID[id] = name
	}
	for id, name := range s.names {
		if byID[id] == name {
			continue
		}
		var err error
		if to := byID[id]; to == "" {
			err = s.st.DeleteRepoByName(s.Context(), name)
			delete(s.names, id)
		} else {
			var repo *domain.Repo
			if repo, err = s.st.GetRepoByName(s.Context(), name); err == nil {
				repo.Name, s.names[id] = to, to
				err = s.st.UpdateRepo(s.Context(), repo)
			}
		}
		if err != nil {
			s.Fatal(err)
		}
	}
	for id, name := range byID {
		if s.names[id] != "" {
			continue
		}
		if err := s.st.CreateRepo(s.Context(), &domain.Repo{Name: name, Private: true}); err != nil {
			s.Fatal(err)
		}
		repo, err := s.st.GetRepoByName(s.Context(), name)
		if err != nil {
			s.Fatal(err)
		}
		s.names[id], s.ids[id] = name, repo.ID
	}
}

// grant replaces the policy with grants "<permission>:<repo_id>" of caller.
func (s *receiptSequence) grant(caller string, grants []string) {
	s.Helper()
	var rules []string
	for _, g := range grants {
		i := strings.LastIndex(g, ":")
		if name := s.names[g[i+1:]]; name != "" {
			rules = append(rules, fmt.Sprintf(`{"repo": %q, "principals": [%q], "capabilities": [%q]}`, name, strings.TrimPrefix(caller, "user:"), g[:i]))
		}
	}
	if _, err := policy.Save(s.Context(), s.st, mustPolicy(s.T, `{"combine": [`+strings.Join(rules, ",")+`]}`), s.revision, "t", ""); err != nil {
		s.Fatal(err)
	}
	s.revision++
}

// do makes a call and returns its status and body.
func (s *receiptSequence) do(c *receiptCallVector) (int, []byte) {
	s.Helper()
	s.w.call.Store(c)
	if c.Repositories != nil {
		s.repositories(c.Repositories)
	}
	s.grant(c.Caller, c.CombineGrants)

	trusted := c.Authorities
	if trusted == nil {
		trusted = s.w.vectors.World.Authorities
	}
	at := map[string]string{}
	for authority, proves := range trusted {
		at[authority] = s.w.servers[proves]
	}
	jobs, err := nexus.New(nexus.Config{
		Authorities: at, CertFile: filepath.Join(s.w.dir, "combine.crt"), KeyFile: filepath.Join(s.w.dir, "combine.key"),
		CACertFile: filepath.Join(s.w.dir, "nexus-ca.pem"),
	})
	if err != nil {
		s.Fatal(err)
	}
	service := receipts.New(receipts.Config{
		Store: s.st, Jobs: jobs, Factories: s.w.factories, Now: func() time.Time { return c.Now },
		NewID: func() string {
			if id, ok := c.Body["receipt_id"].(string); ok {
				return id
			}
			return "rcpt_not_expected"
		},
	})
	ctx := domain.WithStoreContext(s.Context(), s.st)
	ctx = policy.WithProviderContext(ctx, policy.NewProvider(s.st, nil, policy.Bootstrap{}))
	ctx = receipts.WithContext(ctx, service)
	router := newRoutes(ctx, NewHTTPAuth(HTTPAuthOptions{OIDCValidator: callerToken{}, Store: s.st}), nil)

	method, path, _ := strings.Cut(c.Route, " ")
	path = strings.NewReplacer("{repo}", c.Repo, "{receipt_id}", c.ReceiptID).Replace(path)
	q := url.Values{}
	if c.CommitSHA != "" {
		q.Set("commit_sha", c.CommitSHA)
	}
	if c.PageSize != 0 {
		q.Set("page_size", strconv.Itoa(c.PageSize))
	}
	if c.PageToken != "" {
		token, ok := s.tokens[c.PageToken]
		if !ok {
			s.Fatalf("no page token %s yet", c.PageToken)
		}
		q.Set("page_token", token)
	}
	r := httptest.NewRequestWithContext(ctx, method, path+"?"+q.Encode(), strings.NewReader(string(c.Request)))
	if c.Caller != "" {
		r.Header.Set("Authorization", "Bearer "+c.Caller)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)
	return rec.Code, rec.Body.Bytes()
}

// like turns an answer into the terms of the vectors.
func (s *receiptSequence) like(body []byte, want map[string]any) map[string]any {
	s.Helper()
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		s.Fatalf("answer %s: %v", body, err)
	}
	rename := func(v any) {
		if r, ok := v.(map[string]any); ok && r["repo_id"] != nil {
			for id, here := range s.ids {
				if r["repo_id"] == strconv.FormatInt(here, 10) {
					r["repo_id"] = id
					break
				}
			}
		}
	}
	rename(got)
	if list, ok := got["receipts"].([]any); ok {
		for _, r := range list {
			rename(r)
		}
	}
	if token, ok := got["next_page_token"].(string); ok {
		if name, ok := want["next_page_token"].(string); ok {
			s.tokens[name], got["next_page_token"] = token, name
		}
	}
	// The text of a message is free.
	if got["message"] != nil && want["message"] != nil {
		got["message"] = want["message"]
	}
	return got
}

// All sequences of Proto's contract tests, through the real handler and the real clients
// for Nexus and Factory.
func TestBuildReceiptContractSequences(t *testing.T) {
	w := newReceiptWorld(t)
	last := map[string]string{}
	for _, v := range w.vectors.Sequences {
		t.Run(v.ID, func(t *testing.T) {
			s := newReceiptSequence(t, w)
			for i := range v.Calls {
				c := &v.Calls[i]
				status, body := s.do(c)
				if got := s.like(body, c.Body); status != c.Status || !reflect.DeepEqual(got, c.Body) {
					t.Fatalf("call %d, %s\n got %d %v\nwant %d %v", i+1, c.Route, status, got, c.Status, c.Body)
				}
				last[v.ID] = fmt.Sprintf("%d %s", status, body)
			}
		})
	}
	if len(last) != len(w.vectors.Sequences) || len(last) < 99 {
		t.Errorf("ran %d of %d sequences, want at least 99", len(last), len(w.vectors.Sequences))
	}
	for _, pair := range w.vectors.SameAnswer {
		if last[pair[0]] == "" || last[pair[0]] != last[pair[1]] {
			t.Errorf("%s and %s differ:\n%s\n%s", pair[0], pair[1], last[pair[0]], last[pair[1]])
		}
	}
}

func TestBuildReceiptContractRequests(t *testing.T) {
	w := newReceiptWorld(t)
	good := w.vectors.Sequences[0].Calls[0]
	for _, v := range w.vectors.Requests {
		t.Run(v.ID, func(t *testing.T) {
			c := good
			c.Request = v.Body
			status, body := newReceiptSequence(t, w).do(&c)
			var refused combinev1.BuildReceiptError
			if v.Field == "" {
				if status != http.StatusCreated {
					t.Errorf("answer = %d %s", status, body)
				}
			} else if err := wire.Unmarshal(body, &refused); err != nil || status != http.StatusBadRequest || refused.GetCode() != refusedArgument || refused.GetField() != v.Field {
				t.Errorf("answer = %d %s, want field %s", status, body, v.Field)
			}
		})
	}
}

func TestBuildReceiptContractErrors(t *testing.T) {
	here := map[combinev1.BuildReceiptErrorCode]int{}
	for _, r := range receiptRefusals {
		here[r.code] = r.status
	}
	for _, r := range []receiptRefusal{signInRefusal, permissionRefusal, repositoryRefusal, unavailableRefusal, internalRefusal} {
		here[r.code] = r.status
	}
	want := map[combinev1.BuildReceiptErrorCode]int{}
	for _, e := range readReceiptVectors(t).Errors {
		var body combinev1.BuildReceiptError
		if err := wire.Unmarshal(e.Body, &body); err != nil {
			t.Fatal(err)
		}
		want[body.GetCode()] = e.Status
	}
	if !reflect.DeepEqual(here, want) {
		t.Errorf("statuses = %v, want %v", here, want)
	}
}
