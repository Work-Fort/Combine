package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/transfers"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/revisionsource"
)

type vectorBundle struct {
	SHA256        string   `json:"sha256"`
	Size          int64    `json:"size_bytes"`
	Decompressed  int64    `json:"decompressed_bytes"`
	Objects       int      `json:"object_count"`
	Seconds       int      `json:"verification_seconds"`
	Refs          []string `json:"refs"`
	Prerequisites []string `json:"prerequisites"`
	Unexpected    bool     `json:"unexpected_objects"`
	Commits       []struct {
		SHA     string   `json:"sha"`
		Parents []string `json:"parents"`
		Tree    string   `json:"tree"`
		Unsafe  string   `json:"unsafe"`
	} `json:"commits"`
}

type vectorRepo struct {
	ID        string              `json:"id"`
	Default   string              `json:"default_branch"`
	Protected []string            `json:"protected_branches"`
	Approved  []string            `json:"approved_base_refs"`
	Branches  map[string]string   `json:"branches"`
	Reachable map[string][]string `json:"reachable"`
}

type vectorTransferCall struct {
	Route    string            `json:"route"`
	Caller   string            `json:"caller"`
	Grants   []string          `json:"grants"`
	Now      time.Time         `json:"now"`
	Repo     string            `json:"repo"`
	OfferID  string            `json:"offer_id"`
	ImportID string            `json:"import_id"`
	Request  json.RawMessage   `json:"request"`
	Export   string            `json:"export"`
	Upload   string            `json:"upload"`
	Source   json.RawMessage   `json:"source"`
	Status   int               `json:"status"`
	Body     map[string]any    `json:"body"`
	Bytes    string            `json:"bytes"`
	Headers  map[string]string `json:"headers"`
}

type vectorTransferSequence struct {
	ID     string               `json:"id"`
	After  string               `json:"after"`
	Calls  []vectorTransferCall `json:"calls"`
	Target struct {
		Branches map[string]string `json:"branches"`
		Served   []string          `json:"served_commits"`
	} `json:"target"`
}

type vectorRequest struct {
	ID    string          `json:"id"`
	Type  string          `json:"type"`
	Body  json.RawMessage `json:"body"`
	Field string          `json:"field"`
}

type transferVectors struct {
	Requests    []vectorRequest `json:"requests"`
	RefusedJSON []vectorRequest `json:"refused_json"`
	Errors      []struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body"`
	} `json:"errors"`
	World struct {
		Source struct {
			FortID       string            `json:"fort_id"`
			Repositories map[string]string `json:"repositories"`
			Peers        map[string]string `json:"peers"`
		} `json:"source"`
		Target struct {
			FortID       string                `json:"fort_id"`
			Repositories map[string]vectorRepo `json:"repositories"`
			Peers        map[string]string     `json:"peers"`
		} `json:"target"`
		Bundles map[string]vectorBundle `json:"bundles"`
	} `json:"world"`
	Sequences []vectorTransferSequence `json:"sequences"`
}

func readTransferVectors(t *testing.T) *transferVectors {
	t.Helper()
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatalf("find Proto: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "revision_transfer.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v transferVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

// vectorFiles stands for Git, with the bundles of the vectors by name.
type vectorFiles struct {
	domain.RevisionFiles
	w          *transferWorld
	offers     map[string]string
	quarantine map[string][]string
	served     []string
}

func (f *vectorFiles) bundle(name string, lim domain.TransferLimits) (*domain.TransferBundle, error) {
	v, ok := f.w.vectors.World.Bundles[name]
	if !ok {
		return nil, fmt.Errorf("no bundle %q", name)
	}
	if v.Seconds > int(lim.Verification.Seconds()) {
		return nil, domain.RefuseTransfer(domain.TransferLimitExceeded, domain.TransferLimitTime)
	}
	b := &domain.TransferBundle{
		SHA256: v.SHA256, Size: v.Size, Refs: v.Refs, Prerequisites: v.Prerequisites, DecompressedBytes: v.Decompressed, ObjectCount: v.Objects, UnexpectedObjects: v.Unexpected,
	}
	for _, c := range v.Commits {
		b.Commits = append(b.Commits, domain.TransferCommit{SHA: c.SHA, Tree: c.Tree, Parents: c.Parents, Unsafe: c.Unsafe != ""})
	}
	return b, nil
}

func (f *vectorFiles) MakeOffer(_ context.Context, _, id, _, _ string, lim domain.TransferLimits) (*domain.TransferBundle, error) {
	f.offers[id] = f.w.call.Export
	return f.bundle(f.w.call.Export, lim)
}

func (f *vectorFiles) OpenOffer(id string) (io.ReadCloser, error) {
	name, ok := f.offers[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	content := make([]byte, f.w.vectors.World.Bundles[name].Size)
	copy(content, name)
	return io.NopCloser(bytes.NewReader(content)), nil
}

func (f *vectorFiles) RemoveOffer(id string) error {
	delete(f.offers, id)
	return nil
}

func (f *vectorFiles) OfferIDs() ([]string, error) { return slices.Collect(maps.Keys(f.offers)), nil }

func (f *vectorFiles) Receive(_ context.Context, r io.Reader, limit int64) (*domain.ReceivedBundle, error) {
	name, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	v := f.w.vectors.World.Bundles[string(name)]
	if v.Size > limit {
		return nil, domain.RefuseTransfer(domain.TransferLimitExceeded, domain.TransferLimitBundle)
	}
	return &domain.ReceivedBundle{Name: string(name), SHA256: v.SHA256, Size: v.Size}, nil
}

func (f *vectorFiles) Discard(*domain.ReceivedBundle) error { return nil }

func (f *vectorFiles) Inspect(_ context.Context, _ string, b *domain.ReceivedBundle, _, _ string, lim domain.TransferLimits) (*domain.TransferBundle, error) {
	return f.bundle(b.Name, lim)
}

func (f *vectorFiles) Quarantine(_ context.Context, b *domain.ReceivedBundle, _ int64, id, _ string) error {
	found, err := f.bundle(b.Name, domain.DefaultTransferLimits())
	if err == nil {
		f.quarantine[id] = found.CommitSHAs()
	}
	return err
}

func (f *vectorFiles) QuarantinedIDs(int64) ([]string, error) { return nil, nil }

func (f *vectorFiles) PromoteImport(_ context.Context, _ int64, id, repo, branch, head string) error {
	branches := f.w.branches[repo]
	if at := branches[branch]; at != "" && at != head {
		return domain.ErrRefConflict
	}
	branches[branch] = head
	f.served = append(f.served, f.quarantine[id]...)
	return nil
}

// Open and the methods of vectorGit stand for the repositories of the target.
func (w *transferWorld) Open(name string) (domain.GitRepository, error) {
	return vectorGit{w: w, name: name}, nil
}

type vectorGit struct {
	domain.GitRepository
	w    *transferWorld
	name string
}

func (g vectorGit) RefID(ref string) (string, error) {
	if at := g.w.branches[g.name][strings.TrimPrefix(ref, "refs/heads/")]; at != "" {
		return at, nil
	}
	return "", domain.ErrReferenceNotExist
}

func (g vectorGit) HasCommit(ctx context.Context, id string) bool {
	for _, tip := range g.w.branches[g.name] {
		if ok, _ := g.IsAncestor(ctx, id, tip); ok {
			return true
		}
	}
	return false
}

func (g vectorGit) IsAncestor(_ context.Context, ancestor, tip string) (bool, error) {
	repo := g.w.vectors.World.Target.Repositories[g.name]
	for branch, at := range repo.Branches {
		if at == tip && slices.Contains(repo.Reachable["refs/heads/"+branch], ancestor) {
			return true, nil
		}
	}
	return false, nil
}

func (w *transferWorld) ApprovedTransferBase(_ context.Context, repo *domain.Repo, branch string) (bool, error) {
	return slices.Contains(w.vectors.World.Target.Repositories[repo.Name].Approved, "refs/heads/"+branch), nil
}

func (w *transferWorld) ProtectedBranch(_ context.Context, repo *domain.Repo, branch string) (bool, error) {
	r := w.vectors.World.Target.Repositories[repo.Name]
	return branch == r.Default || slices.Contains(r.Protected, branch), nil
}

// transferFort is one of the two Combines.
type transferFort struct {
	st       domain.Store
	router   http.Handler
	names    map[string]string // of the repositories, by the ID in the vectors
	ids      map[string]string // of the repositories here, by the ID in the vectors
	revision int64
}

// transferWorld has both Forts. The target asks the source with its real client. Calls run
// one after another.
type transferWorld struct {
	*testing.T
	domain.GitRepositories
	vectors        *transferVectors
	call           *vectorTransferCall
	branches       map[string]map[string]string
	files          *vectorFiles
	source, target *transferFort
	// ids has the ID here of each offer and import of the vectors.
	ids map[string]string
}

func newTransferWorld(t *testing.T, v *transferVectors) *transferWorld {
	t.Helper()
	w := &transferWorld{T: t, vectors: v, branches: map[string]map[string]string{}, ids: map[string]string{}}
	w.files = &vectorFiles{w: w, offers: map[string]string{}, quarantine: map[string][]string{}}
	targets := map[string]string{}
	for name, r := range v.World.Target.Repositories {
		targets[name], w.branches[name] = r.ID, maps.Clone(r.Branches)
	}
	conf := transfers.Config{
		Files: w.files, Repos: w, Branches: w, Limits: domain.DefaultTransferLimits(),
		Now: func() time.Time { return w.call.Now },
	}
	conf.FortID, conf.Recipients = v.World.Source.FortID, v.World.Source.Peers
	w.source = w.fort(conf, v.World.Source.Repositories, "a")

	certs := &receiptWorld{T: t, dir: t.TempDir()}
	certs.cert("combine")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(w.confirm))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	ca := filepath.Join(certs.dir, "ca.pem")
	certs.write(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	sources := map[string]string{}
	for fort := range v.World.Target.Peers {
		sources[fort] = srv.URL
	}
	conf.FortID, conf.Recipients = v.World.Target.FortID, nil
	var err error
	if conf.Sources, err = revisionsource.New(revisionsource.Config{
		Sources: sources, Identities: v.World.Target.Peers, CACertFile: ca,
		CertFile: filepath.Join(certs.dir, "combine.crt"), KeyFile: filepath.Join(certs.dir, "combine.key"),
	}); err != nil {
		t.Fatal(err)
	}
	w.target = w.fort(conf, targets, "b")
	return w
}

// fort makes a Combine whose repositories have IDs that differ from those of the other one.
func (w *transferWorld) fort(conf transfers.Config, repos map[string]string, other string) *transferFort {
	w.Helper()
	f := &transferFort{st: openTestStore(w.T), names: map[string]string{}, ids: map[string]string{}}
	names := slices.Sorted(maps.Keys(repos))
	if other == "b" {
		names = append([]string{"unrelated", "unrelated2"}, names...)
	}
	for _, name := range names {
		if err := f.st.CreateRepo(w.Context(), &domain.Repo{Name: name, Private: true}); err != nil {
			w.Fatal(err)
		}
		repo, err := f.st.GetRepoByName(w.Context(), name)
		if err != nil {
			w.Fatal(err)
		}
		if id := repos[name]; id != "" {
			f.names[id], f.ids[id] = name, strconv.FormatInt(repo.ID, 10)
		}
	}
	conf.Store = f.st
	ctx := domain.WithStoreContext(w.Context(), f.st)
	ctx = transfers.WithContext(ctx, transfers.New(conf))
	routes := newRoutes(ctx, NewHTTPAuth(HTTPAuthOptions{OIDCValidator: callerToken{}, Store: f.st}), nil)
	f.router = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		// A provider keeps the policy for a while, and every call has another one.
		routes.ServeHTTP(rw, r.WithContext(policy.WithProviderContext(ctx, policy.NewProvider(f.st, nil, policy.Bootstrap{}))))
	})
	return f
}

// grant replaces the policy of a Fort with grants of caller.
func (w *transferWorld) grant(f *transferFort, caller string, grants []string) {
	var rules []string
	for _, g := range grants {
		repo := "*"
		if i := strings.LastIndex(g, ":repo_"); i >= 0 {
			if repo, g = f.names[g[i+1:]], g[:i]; repo == "" {
				continue
			}
		}
		rules = append(rules, fmt.Sprintf(`{"repo": %q, "principals": [%q], "capabilities": [%q]}`, repo, caller, g))
	}
	p, err := policy.Parse([]byte(`{"combine": [` + strings.Join(rules, ",") + `]}`))
	if err == nil {
		_, err = policy.Save(w.Context(), f.st, p, f.revision, "t", "")
	}
	if err != nil {
		w.Error(err)
	}
	f.revision++
}

// confirm is the source as the target reaches it, with its certificate instead of a token.
func (w *transferWorld) confirm(rw http.ResponseWriter, r *http.Request) {
	if string(w.call.Source) == `"unavailable"` {
		rw.WriteHeader(http.StatusBadGateway)
		return
	}
	if len(r.TLS.PeerCertificates) == 0 || r.TLS.PeerCertificates[0].Subject.CommonName != "combine" || r.Header.Get("Authorization") != "" {
		w.Errorf("the source got the credentials %v", r.Header)
	}
	principal := w.vectors.World.Target.Peers["fort_a"]
	w.grant(w.source, principal, []string{policy.CapTransferFetch})
	r.TLS = nil // the server of this test can't check the certificate
	r.Header.Set("Authorization", "Bearer "+principal)
	rec := httptest.NewRecorder()
	w.source.router.ServeHTTP(rec, r)
	body := rec.Body.Bytes()
	if w.call.Source != nil {
		var fields map[string]any
		if err := json.Unmarshal(body, &fields); err != nil {
			w.Error(err)
		}
		if err := json.Unmarshal(w.call.Source, &fields); err != nil {
			w.Error(err)
		}
		body, _ = json.Marshal(fields)
	}
	rw.WriteHeader(rec.Code)
	_, _ = rw.Write(body)
}

// here returns text of the vectors with the IDs here.
func (w *transferWorld) here(s string) string {
	for theirs, ours := range w.ids {
		s = strings.ReplaceAll(s, theirs, ours)
	}
	for theirs, ours := range w.target.ids { // requests only have those of the target
		s = strings.ReplaceAll(s, `"`+theirs+`"`, `"`+ours+`"`)
	}
	return s
}

func transferForm(request []byte, upload string) (*bytes.Buffer, string) {
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	for _, p := range []struct{ name, kind, body string }{{"request", "application/json", string(request)}, {"bundle", gitBundleType, upload}} {
		part, _ := mw.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="` + p.name + `"`}, "Content-Type": {p.kind}})
		_, _ = io.WriteString(part, p.body)
	}
	_ = mw.Close()
	return &form, mw.FormDataContentType()
}

func (w *transferWorld) do(c *vectorTransferCall) *httptest.ResponseRecorder {
	w.Helper()
	w.call = c
	fort := w.target
	if strings.Contains(c.Route, "offers") {
		fort = w.source
	}
	w.grant(fort, c.Caller, c.Grants)
	method, path, _ := strings.Cut(c.Route, " ")
	path = strings.NewReplacer("{repo}", c.Repo, "{offer_id}", w.here(c.OfferID), "{import_id}", w.here(c.ImportID)).Replace(path)
	body, kind := bytes.NewBufferString(w.here(string(c.Request))), "application/json"
	if strings.HasSuffix(path, "/revision-imports") && method == http.MethodPost {
		body, kind = transferForm(body.Bytes(), c.Upload)
	}
	r := httptest.NewRequestWithContext(w.Context(), method, path, body)
	r.Header.Set("Content-Type", kind)
	if c.Caller != "" {
		r.Header.Set("Authorization", "Bearer "+c.Caller)
	}
	rec := httptest.NewRecorder()
	fort.router.ServeHTTP(rec, r)
	return rec
}

// like turns an answer into the terms of the vectors.
func (w *transferWorld) like(raw []byte, want map[string]any) map[string]any {
	w.Helper()
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		w.Fatalf("answer %s: %v", raw, err)
	}
	for _, name := range []string{"offer_id", "import_id"} { // new ones
		if theirs, ok := want[name].(string); ok && got[name] != nil && w.ids[theirs] == "" {
			w.ids[theirs] = got[name].(string)
		}
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case map[string]any:
			for k := range v {
				v[k] = walk(v[k])
				for field, f := range map[string]*transferFort{"source_repo_id": w.source, "target_repo_id": w.target} {
					for theirs, ours := range f.ids {
						if k == field && v[k] == ours {
							v[k] = theirs
						}
					}
				}
			}
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
		case string:
			for theirs, ours := range w.ids {
				v = strings.ReplaceAll(v, ours, theirs)
			}
			return v
		}
		return v
	}
	walk(got)
	if got["message"] != nil && want["message"] != nil { // the text is free
		got["message"] = want["message"]
	}
	return got
}

// calls returns those of a sequence with those that come first.
func (v *transferVectors) calls(t *testing.T, id string) []vectorTransferCall {
	t.Helper()
	i := slices.IndexFunc(v.Sequences, func(s vectorTransferSequence) bool { return s.ID == id })
	if i < 0 {
		t.Fatalf("no sequence %q", id)
	}
	s := v.Sequences[i]
	if s.After == "" {
		return slices.Clone(s.Calls)
	}
	return append(v.calls(t, s.After), s.Calls...)
}

// All sequences of Proto's contract tests, through the real routes, service, store and
// client of the source.
func TestRevisionTransferContractSequences(t *testing.T) {
	v := readTransferVectors(t)
	if len(v.Sequences) < 106 {
		t.Errorf("only %d sequences", len(v.Sequences))
	}
	for _, s := range v.Sequences {
		t.Run(s.ID, func(t *testing.T) {
			w := newTransferWorld(t, v)
			for n, c := range v.calls(t, s.ID) {
				rec := w.do(&c)
				if rec.Header().Get("Cache-Control") != "private, no-store" {
					t.Errorf("call %d: Cache-Control %q", n, rec.Header().Get("Cache-Control"))
				}
				if c.Bytes != "" {
					body := rec.Body.String()
					if rec.Code != c.Status || !strings.HasPrefix(body, c.Bytes+"\x00") || strconv.Itoa(len(body)) != c.Headers["Content-Length"] {
						t.Errorf("call %d: got %d and %d bytes", n, rec.Code, len(body))
					}
					for name, value := range c.Headers {
						if got := rec.Header().Get(name); got != value {
							t.Errorf("call %d: %s = %q, want %q", n, name, got, value)
						}
					}
					continue
				}
				if got := w.like(rec.Body.Bytes(), c.Body); rec.Code != c.Status || !reflect.DeepEqual(got, c.Body) {
					t.Fatalf("call %d, %s\n got %d %v\nwant %d %v", n, c.Route, rec.Code, got, c.Status, c.Body)
				}
			}
			if !maps.Equal(w.branches["app"], s.Target.Branches) || !slices.Equal(w.files.served, s.Target.Served) {
				t.Errorf("target has %v and serves %v, want %+v", w.branches["app"], w.files.served, s.Target)
			}
		})
	}
}

// All requests of the contract tests, each in the place of a good one.
func TestRevisionTransferContractRequests(t *testing.T) {
	v := readTransferVectors(t)
	good := map[string][2]string{ // the sequence, and the end of the route
		"CreateRevisionOfferRequest": {"offer", "/revision-offers"}, "RevokeRevisionOfferRequest": {"revoked", "/revoke"},
		"ImportRevisionRequest": {"imported", "/revision-imports"}, "PromoteRevisionImportRequest": {"promoted", "/promote"},
	}
	run := func(t *testing.T, r vectorRequest) (int, *combinev1.RevisionTransferError) {
		at, ok := good[strings.TrimPrefix(r.Type, "workfort.combine.v1.")]
		if !ok {
			t.Skipf("%s is not a request", r.Type)
		}
		w := newTransferWorld(t, v)
		for _, c := range v.calls(t, at[0]) {
			last := strings.HasPrefix(c.Route, "POST ") && strings.HasSuffix(c.Route, at[1])
			if last {
				c.Request = r.Body
			}
			rec := w.do(&c)
			if last {
				var refused combinev1.RevisionTransferError
				if rec.Code >= 400 {
					if err := wire.Unmarshal(rec.Body.Bytes(), &refused); err != nil {
						t.Fatalf("answer %d %s: %v", rec.Code, rec.Body, err)
					}
				}
				return rec.Code, &refused
			}
			w.like(rec.Body.Bytes(), c.Body)
		}
		t.Fatal("no such call")
		return 0, nil
	}
	for _, r := range v.Requests {
		t.Run(r.ID, func(t *testing.T) {
			status, refused := run(t, r)
			if bad := status == http.StatusBadRequest; bad != (r.Field != "") || refused.GetField() != r.Field && bad || status >= 500 {
				t.Errorf("answer = %d %v, want field %q", status, refused, r.Field)
			}
		})
	}
	for _, r := range v.RefusedJSON {
		t.Run(r.ID, func(t *testing.T) {
			if status, refused := run(t, r); status != http.StatusBadRequest {
				t.Errorf("answer = %d %v", status, refused)
			}
		})
	}
}

func TestRevisionTransferContractErrors(t *testing.T) {
	here := map[combinev1.RevisionTransferErrorCode]int{internalTransferRefusal.code: internalTransferRefusal.status}
	for _, r := range transferRefusals {
		here[r.code] = r.status
	}
	want := map[combinev1.RevisionTransferErrorCode]int{}
	for _, e := range readTransferVectors(t).Errors {
		var body combinev1.RevisionTransferError
		if err := wire.Unmarshal(e.Body, &body); err != nil {
			t.Fatal(err)
		}
		want[body.GetCode()] = e.Status
	}
	if !reflect.DeepEqual(here, want) {
		t.Errorf("statuses = %v, want %v", here, want)
	}
}
