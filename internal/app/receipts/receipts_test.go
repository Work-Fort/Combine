package receipts_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Combine/internal/app/receipts"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/teststore"
)

const (
	repoID    = 7
	index     = "application/vnd.oci.image.index.v1+json"
	authority = "nexus.example.test"
)

var (
	commit = strings.Repeat("c", 40)
	hexA   = strings.Repeat("a", 64)
	hexB   = strings.Repeat("b", 64)
	target = domain.ImageTarget{FactoryID: "f1", NamespaceID: "n1", ImageRepoID: "i1"}
)

// world is a Nexus and Factories that say what a test sets.
type world struct {
	*testing.T
	*receipts.Service
	*services
	store domain.Store
}

type services struct {
	job      *domain.BuildJob
	jobErr   error
	asked    []string // authorities
	image    *domain.ContainerImage
	imageErr error
	down     error
	// may has the targets that each token may read.
	may map[string][]domain.ImageTarget
}

func (w *services) BuildJob(_ context.Context, authority, _ string) (*domain.BuildJob, error) {
	w.asked = append(w.asked, authority)
	return w.job, w.jobErr
}

func (w *services) Readable(_ context.Context, as domain.RegistryCredential, targets []domain.ImageTarget) ([]domain.ImageTarget, error) {
	if w.down != nil {
		return nil, w.down
	}
	var out []domain.ImageTarget
	for _, t := range targets {
		if slices.Contains(w.may[as.Bearer()], t) {
			out = append(out, t)
		}
	}
	return out, nil
}

func (w *services) Image(context.Context, domain.RegistryCredential, domain.ImageTarget, string) (*domain.ContainerImage, error) {
	return w.image, w.imageErr
}

func (w *services) Repository(_ context.Context, _ domain.RegistryCredential, t domain.ImageTarget) (*domain.ImageRepository, error) {
	return &domain.ImageRepository{Target: t}, nil
}

func (w *services) Images(context.Context, domain.RegistryCredential, domain.ImageTarget, int, string) (*domain.ContainerImagePage, error) {
	return &domain.ContainerImagePage{Images: []*domain.ContainerImage{w.image}}, nil
}

func dispatch() domain.BuildDispatch {
	return domain.BuildDispatch{
		RepoID: repoID, NexusAuthority: authority, BuildJobID: "job", OutputKey: "image", Attempts: []int32{1, 2}, CommitSHA: commit,
		WorkflowRef: "build.yml", WorkflowRevision: commit, BuilderIdentity: "builder", Target: target,
	}
}

// publish makes both say that the attempt published the image.
func (w *world) publish(attempt int32, hex string) {
	w.job = &domain.BuildJob{ID: "job", Attempt: attempt, State: "done", ResolvedSourceCommit: commit, Sink: &domain.BuildSink{
		Type: "oci-image", Digest: hex, Image: &domain.BuildSinkImage{Target: target, OutputKey: "image", MediaType: index, ManifestDigest: "sha256:" + hex},
	}}
	w.image = &domain.ContainerImage{Target: target, Digest: "sha256:" + hex, MediaType: index}
}

func newWorld(t *testing.T) *world {
	w := &world{T: t, store: teststore.Open(t), services: &services{may: map[string][]domain.ImageTarget{"ann": {target}, "bob": {target}}}}
	w.Service = receipts.New(receipts.Config{Store: w.store, Jobs: w.services, Factories: w.services})
	if err := w.RecordDispatch(t.Context(), dispatch()); err != nil {
		t.Fatal(err)
	}
	w.publish(1, hexA)
	return w
}

func caller(name string) receipts.Caller {
	return receipts.Caller{ID: name, Factory: domain.NewRegistryCredential(name)}
}

func request(key string) receipts.Request {
	return receipts.Request{Key: key, JobID: "job", Attempt: 1, OutputKey: "image"}
}

func (w *world) refused(err error, reason receipts.Reason, field string) {
	w.Helper()
	var e *receipts.Error
	if !errors.As(err, &e) || e.Reason != reason || e.Field != field {
		w.Errorf("error = %v, want %s (%s)", err, reason, field)
	}
}

func (w *world) verified(by string, req receipts.Request, created bool) *domain.BuildReceipt {
	w.Helper()
	r, c, err := w.Verify(w.Context(), caller(by), repoID, req)
	if err != nil || c != created {
		w.Fatalf("verify = %+v, created %v, %v; want created %v", r, c, err, created)
	}
	return r
}

func (w *world) none() {
	w.Helper()
	if l, _, err := w.List(w.Context(), caller("ann"), repoID, "", receipts.Page{}); err != nil || len(l) != 0 {
		w.Errorf("receipts = %v, %v; want none", l, err)
	}
}

func TestVerifyComparesAllEvidence(t *testing.T) {
	type sink = domain.BuildSink
	for name, c := range map[string]struct {
		change func(*world)
		reason receipts.Reason
		field  string
	}{
		"another job":            {func(w *world) { w.job.ID = "x" }, receipts.EvidenceMismatch, "job.id"},
		"another attempt":        {func(w *world) { w.job.Attempt = 2 }, receipts.AttemptMismatch, ""},
		"still running":          {func(w *world) { w.job.State = "running" }, receipts.BuildNotDone, ""},
		"no commit":              {func(w *world) { w.job.ResolvedSourceCommit = "" }, receipts.EvidenceMissing, "resolved_source_commit"},
		"another commit":         {func(w *world) { w.job.ResolvedSourceCommit = strings.Repeat("d", 40) }, receipts.EvidenceMismatch, "resolved_source_commit"},
		"short commit":           {func(w *world) { w.job.ResolvedSourceCommit = commit[:12] }, receipts.EvidenceMismatch, "resolved_source_commit"},
		"nothing published":      {func(w *world) { w.job.Sink = nil }, receipts.EvidenceMissing, "sink_receipt"},
		"another sink":           {func(w *world) { w.job.Sink.Type = "web-bundle" }, receipts.EvidenceMismatch, "sink_receipt.type"},
		"no image":               {func(w *world) { w.job.Sink.Image = nil }, receipts.EvidenceMissing, "sink_receipt.oci_image"},
		"malformed digest":       {func(w *world) { w.job.Sink.Digest = strings.ToUpper(hexA) }, receipts.EvidenceMismatch, "sink_receipt.digest"},
		"digests differ":         {func(w *world) { w.job.Sink.Digest = hexB }, receipts.EvidenceMismatch, "sink_receipt.oci_image.manifest_digest"},
		"another factory":        {func(w *world) { w.job.Sink.Image.Target.FactoryID = "f2" }, receipts.EvidenceMismatch, "sink_receipt.oci_image.registry_id"},
		"another namespace":      {func(w *world) { w.job.Sink.Image.Target.NamespaceID = "n2" }, receipts.EvidenceMismatch, "sink_receipt.oci_image.namespace_id"},
		"recreated repository":   {func(w *world) { w.job.Sink.Image.Target.ImageRepoID = "i2" }, receipts.EvidenceMismatch, "sink_receipt.oci_image.image_repo_id"},
		"no repository":          {func(w *world) { w.job.Sink.Image.Target.ImageRepoID = "" }, receipts.EvidenceMissing, "sink_receipt.oci_image.image_repo_id"},
		"another output":         {func(w *world) { w.job.Sink.Image.OutputKey = "x" }, receipts.EvidenceMismatch, "sink_receipt.oci_image.output_key"},
		"no media type":          {func(w *world) { w.job.Sink.Image.MediaType = "" }, receipts.EvidenceMissing, "sink_receipt.oci_image.media_type"},
		"not in factory":         {func(w *world) { w.imageErr = domain.ErrNotFound }, receipts.ImageNotFound, ""},
		"factory: digest":        {func(w *world) { w.image.Digest = "sha256:" + hexB }, receipts.EvidenceMismatch, "digest"},
		"factory: media type":    {func(w *world) { w.image.MediaType = "x" }, receipts.EvidenceMismatch, "media_type"},
		"factory: repository":    {func(w *world) { w.image.Target.ImageRepoID = "i2" }, receipts.EvidenceMismatch, "image_repo_id"},
		"factory: namespace":     {func(w *world) { w.image.Target.NamespaceID = "n2" }, receipts.EvidenceMismatch, "namespace_id"},
		"factory: another":       {func(w *world) { w.image.Target.FactoryID = "f2" }, receipts.EvidenceMismatch, "factory_id"},
		"factory down":           {func(w *world) { w.imageErr = errors.New("down") }, receipts.EvidenceUnavailable, ""},
		"nexus not configured":   {func(w *world) { w.jobErr = domain.ErrNexusNotConfigured }, receipts.EvidenceMissing, "nexus_authority"},
		"nexus is somebody else": {func(w *world) { w.jobErr = domain.ErrNexusIdentity }, receipts.EvidenceMismatch, "nexus_authority"},
		"nexus has no such job":  {func(w *world) { w.jobErr = domain.ErrNotFound }, receipts.EvidenceMissing, "job"},
		"nexus down":             {func(w *world) { w.jobErr = errors.New("down") }, receipts.EvidenceUnavailable, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			// What the uploader wrote never helps.
			w.image.Claims = &domain.ImageClaims{Labels: map[string]string{"org.opencontainers.image.revision": commit}}
			c.change(w)
			_, _, err := w.Verify(t.Context(), caller("ann"), repoID, request("k"))
			w.refused(err, c.reason, c.field)
			w.none()

			// A refused call doesn't use up its key.
			w.jobErr, w.imageErr = nil, nil
			w.publish(1, hexA)
			w.verified("ann", request("k"), true)
		})
	}
}

func TestVerifyIsIdempotent(t *testing.T) {
	w := newWorld(t)
	first := w.verified("ann", request("k1"), true)
	if first.Digest != "sha256:"+hexA || first.CommitSHA != commit || first.BuilderIdentity != "builder" || first.Target != target {
		t.Errorf("receipt = %+v", first)
	}
	if !slices.Equal(w.asked, []string{authority}) {
		t.Errorf("asked %v", w.asked)
	}

	// The evidence changes. The first answer stays, and isn't checked again.
	w.publish(1, hexB)
	if again := w.verified("ann", request("k1"), true); *again != *first || len(w.asked) != 1 {
		t.Errorf("replay = %+v, asked %v", again, w.asked)
	}
	_, _, err := w.Verify(t.Context(), caller("ann"), repoID, request("k2"))
	w.refused(err, receipts.OutputConflict, "")
	other := request("k1")
	other.Attempt = 2
	_, _, err = w.Verify(t.Context(), caller("ann"), repoID, other)
	w.refused(err, receipts.IdempotencyConflict, "")

	// Another caller has keys of their own, and the output has one receipt.
	w.publish(1, hexA)
	if same := w.verified("bob", request("k1"), false); *same != *first {
		t.Errorf("another caller = %+v", same)
	}
	// Another attempt is another output.
	w.publish(2, hexB)
	if second := w.verified("ann", receipts.Request{Key: "k3", JobID: "job", Attempt: 2, OutputKey: "image"}, true); second.ID == first.ID {
		t.Error("both attempts have one receipt")
	}
	_, _, err = w.Verify(t.Context(), caller("ann"), repoID, receipts.Request{Key: "k4", JobID: "job", Attempt: 3, OutputKey: "image"})
	w.refused(err, receipts.AttemptMismatch, "")
}

func TestVerifyAtTheSameTime(t *testing.T) {
	w := newWorld(t)
	w.may["ann"] = []domain.ImageTarget{target}
	svc := receipts.New(receipts.Config{Store: w.store, Jobs: fixedJobs{w.job}, Factories: w.services})
	var wg sync.WaitGroup
	ids, created := make([]string, 8), make([]bool, 8)
	for i := range ids {
		wg.Go(func() {
			r, c, err := svc.Verify(t.Context(), caller("ann"), repoID, request(string(rune('a'+i))))
			if err != nil {
				t.Error(err)
				return
			}
			ids[i], created[i] = r.ID, c
		})
	}
	wg.Wait()
	n := 0
	for _, c := range created {
		if c {
			n++
		}
	}
	if len(slices.Compact(ids)) != 1 || n != 1 {
		t.Errorf("receipts %v, created %v", ids, created)
	}
}

type fixedJobs struct{ job *domain.BuildJob }

func (j fixedJobs) BuildJob(context.Context, string, string) (*domain.BuildJob, error) {
	return j.job, nil
}

// Without a confirmed right in Factory, nothing tells that a build or receipt exists.
func TestFactoryDecidesWhoSees(t *testing.T) {
	w := newWorld(t)
	r := w.verified("ann", request("k"), true)
	asked := len(w.asked)

	_, _, err := w.Verify(t.Context(), caller("eve"), repoID, request("k"))
	w.refused(err, receipts.BuildNotFound, "")
	_, err = w.Get(t.Context(), caller("eve"), repoID, r.ID)
	w.refused(err, receipts.ReceiptNotFound, "")
	if l, next, err := w.List(t.Context(), caller("eve"), repoID, "", receipts.Page{}); err != nil || len(l) != 0 || next != "" {
		t.Errorf("list = %v, %q, %v", l, next, err)
	}
	if l, err := w.ImageRepositories(t.Context(), caller("eve"), repoID); err != nil || len(l) != 0 {
		t.Errorf("image repositories = %v, %v", l, err)
	}
	if _, err := w.Service.Images(t.Context(), caller("eve"), repoID, "f1", "i1", receipts.Page{}); !errors.Is(err, receipts.ErrNoImageRepository) {
		t.Errorf("images = %v", err)
	}

	// The same IDs in another Factory are another repository.
	w.may["fay"] = []domain.ImageTarget{{FactoryID: "f2", NamespaceID: "n1", ImageRepoID: "i1"}}
	_, err = w.Get(t.Context(), caller("fay"), repoID, r.ID)
	w.refused(err, receipts.ReceiptNotFound, "")
	// So is another Git repository.
	_, err = w.Get(t.Context(), caller("ann"), repoID+1, r.ID)
	w.refused(err, receipts.ReceiptNotFound, "")
	_, _, err = w.Verify(t.Context(), caller("ann"), repoID+1, request("k"))
	w.refused(err, receipts.BuildNotFound, "")

	// A revoked right counts at once, also for an earlier answer.
	w.may["ann"] = nil
	_, _, err = w.Verify(t.Context(), caller("ann"), repoID, request("k"))
	w.refused(err, receipts.BuildNotFound, "")
	if len(w.asked) != asked {
		t.Error("asked Nexus for a caller without access")
	}

	// If Factory can't be asked, the answer is the same whether or not there is something.
	w.down = errors.New("down")
	for _, id := range []int64{repoID, repoID + 1} {
		_, _, err = w.Verify(t.Context(), caller("ann"), id, request("k"))
		w.refused(err, receipts.AuthorizationUnavailable, "")
		_, err = w.Get(t.Context(), caller("ann"), id, r.ID)
		w.refused(err, receipts.AuthorizationUnavailable, "")
		_, _, err = w.List(t.Context(), caller("ann"), id, "", receipts.Page{})
		w.refused(err, receipts.AuthorizationUnavailable, "")
	}
}

func TestListPages(t *testing.T) {
	w := newWorld(t)
	w.verified("ann", request("k1"), true)
	w.publish(2, hexB)
	w.verified("ann", receipts.Request{Key: "k2", JobID: "job", Attempt: 2, OutputKey: "image"}, true)

	one, next, err := w.List(t.Context(), caller("ann"), repoID, commit, receipts.Page{Size: 1})
	if err != nil || len(one) != 1 || next == "" {
		t.Fatalf("page 1 = %v, %q, %v", one, next, err)
	}
	two, end, err := w.List(t.Context(), caller("ann"), repoID, commit, receipts.Page{Size: 1, Token: next})
	if err != nil || len(two) != 1 || end != "" || one[0].ID == two[0].ID {
		t.Fatalf("page 2 = %v, %q, %v", two, end, err)
	}
	for name, c := range map[string]struct {
		by, commit string
		page       receipts.Page
		field      string
	}{
		"token of another caller": {"bob", commit, receipts.Page{Token: next}, "page_token"},
		"token of another list":   {"ann", "", receipts.Page{Token: next}, "page_token"},
		"no token":                {"ann", commit, receipts.Page{Token: "x"}, "page_token"},
		"size":                    {"ann", commit, receipts.Page{Size: -1}, "page_size"},
		"short commit":            {"ann", commit[:7], receipts.Page{}, "commit_sha"},
	} {
		if _, _, err := w.List(t.Context(), caller(c.by), repoID, c.commit, c.page); err == nil {
			t.Errorf("%s: no error", name)
		} else {
			w.refused(err, receipts.InvalidArgument, c.field)
		}
	}
}

func TestRecordDispatchNeverChanges(t *testing.T) {
	w := newWorld(t)
	if err := w.RecordDispatch(t.Context(), dispatch()); err != nil {
		t.Errorf("the same again: %v", err)
	}
	for name, change := range map[string]func(*domain.BuildDispatch){
		"nexus":    func(d *domain.BuildDispatch) { d.NexusAuthority = "other" },
		"commit":   func(d *domain.BuildDispatch) { d.CommitSHA = strings.Repeat("d", 40) },
		"target":   func(d *domain.BuildDispatch) { d.Target.ImageRepoID = "i2" },
		"attempts": func(d *domain.BuildDispatch) { d.Attempts = []int32{1, 2, 3} },
	} {
		d := dispatch()
		change(&d)
		if err := w.RecordDispatch(t.Context(), d); !errors.Is(err, domain.ErrAlreadyExists) {
			t.Errorf("another %s = %v", name, err)
		}
	}
	for name, change := range map[string]func(*domain.BuildDispatch){
		"short commit":    func(d *domain.BuildDispatch) { d.CommitSHA = "abc1234" },
		"moving workflow": func(d *domain.BuildDispatch) { d.WorkflowRevision = "main" },
		"no builder":      func(d *domain.BuildDispatch) { d.BuilderIdentity = "" },
		"no attempts":     func(d *domain.BuildDispatch) { d.Attempts = nil },
		"no factory":      func(d *domain.BuildDispatch) { d.Target.FactoryID = "" },
	} {
		d := dispatch()
		d.BuildJobID = "new"
		change(&d)
		if err := w.RecordDispatch(t.Context(), d); err == nil {
			t.Errorf("%s: recorded", name)
		}
	}
}
