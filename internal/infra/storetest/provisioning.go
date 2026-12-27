package storetest

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Provisioning tests how s stores the keys of calls on behalf of others and the
// use of repositories.
func Provisioning(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	at := time.UnixMilli(1_800_000_000_123)
	key := domain.ProvisioningKey{CallerID: uuid.NewString(), ActorIssuer: "https://id.example.test", ActorSubject: "person-1", TeamID: "tm_1", Operation: "delegate:repo-create", Key: "k"}
	op := func(k domain.ProvisioningKey) *domain.ProvisioningOperation {
		return &domain.ProvisioningOperation{ID: uuid.NewString(), ProvisioningKey: k, RequestHash: "h", RepoName: "orbit", ProjectID: "prj-1", CreatedAt: at}
	}

	// Only one of several equal calls gets the key.
	var wg sync.WaitGroup
	got := make([]bool, 5)
	ops := make([]*domain.ProvisioningOperation, len(got))
	for i := range got {
		ops[i] = op(key)
		wg.Go(func() {
			var err error
			if got[i], err = s.ReserveProvisioning(ctx, ops[i]); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var first *domain.ProvisioningOperation
	for i, ok := range got {
		if ok && first != nil {
			t.Error("two calls got the key")
		}
		if ok {
			first = ops[i]
		}
	}
	if first == nil {
		t.Fatal("no call got the key")
	}
	if found, err := s.LockProvisioning(ctx, key); err != nil || found.ID != first.ID || found.Done || !found.CreatedAt.Equal(at) {
		t.Errorf("reserved = %+v, %v", found, err)
	}
	// Every part belongs to the key.
	for name, change := range map[string]func(*domain.ProvisioningKey){
		"caller": func(k *domain.ProvisioningKey) { k.CallerID += "x" }, "issuer": func(k *domain.ProvisioningKey) { k.ActorIssuer += "x" },
		"subject": func(k *domain.ProvisioningKey) { k.ActorSubject += "x" }, "team": func(k *domain.ProvisioningKey) { k.TeamID += "x" },
		"operation": func(k *domain.ProvisioningKey) { k.Operation += "x" }, "key": func(k *domain.ProvisioningKey) { k.Key += "x" },
	} {
		other := key
		change(&other)
		if _, err := s.LockProvisioning(ctx, other); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("found with another %s: %v", name, err)
		}
	}
	resource := uuid.NewString()
	if _, err := s.FindProvisioning(ctx, key.Operation, resource); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("found before it is done: %v", err)
	}
	first.Status, first.ResourceID, first.Revision, first.Result, first.DoneAt = 201, resource, 1<<40, `{"a":1}`, at.Add(time.Second)
	if err := s.FinishProvisioning(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseProvisioning(ctx, first.ID); err == nil {
		if _, err := s.GetProvisioning(ctx, first.ID); err != nil {
			t.Errorf("a finished operation was forgotten: %v", err)
		}
	}
	first.Done = true
	for name, find := range map[string]func() (*domain.ProvisioningOperation, error){
		"key":      func() (*domain.ProvisioningOperation, error) { return s.LockProvisioning(ctx, key) },
		"id":       func() (*domain.ProvisioningOperation, error) { return s.GetProvisioning(ctx, first.ID) },
		"resource": func() (*domain.ProvisioningOperation, error) { return s.FindProvisioning(ctx, key.Operation, resource) },
	} {
		found, err := find()
		if err != nil {
			t.Errorf("by %s: %v", name, err)
			continue
		}
		if !found.CreatedAt.Equal(first.CreatedAt) || !found.DoneAt.Equal(first.DoneAt) {
			t.Errorf("times by %s = %s, %s", name, found.CreatedAt, found.DoneAt)
		}
		found.CreatedAt, found.DoneAt = first.CreatedAt, first.DoneAt
		if !reflect.DeepEqual(found, first) {
			t.Errorf("by %s = %+v, want %+v", name, found, first)
		}
	}
	// A released key can be used again.
	key.Key = "k2"
	second := op(key)
	for range 2 {
		if ok, err := s.ReserveProvisioning(ctx, second); err != nil || !ok {
			t.Fatalf("reserve = %t, %v", ok, err)
		}
		if err := s.ReleaseProvisioning(ctx, second.ID); err != nil {
			t.Fatal(err)
		}
	}

	name := "use-" + uuid.NewString()
	repo := &domain.Repo{Name: name}
	if err := s.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	use := func(what string, used bool, revision int64) {
		t.Helper()
		if u, err := s.LockRepoUse(ctx, repo.ID); err != nil || u.Used != used || u.Revision != revision || u.Name != name {
			t.Errorf("%s: %+v, %v; want used %t, revision %d", what, u, err, used, revision)
		}
	}
	use("an ordinary repository", true, 1)
	origin := domain.RepoOrigin{Issuer: "i", Subject: "s", Run: "r"}
	if err := s.SetRepoOrigin(ctx, repo.ID, origin); err != nil {
		t.Fatal(err)
	}
	use("a new one", false, 1)
	if u, err := s.LockRepoUse(ctx, repo.ID); err != nil || u.Origin != origin {
		t.Errorf("origin = %+v, %v", u, err)
	}
	hook := &domain.Webhook{RepoID: repo.ID, URL: "https://hooks.example.test/a", Format: domain.WebhookFormatLegacy, Active: true}
	id, err := s.CreateRunWebhook(ctx, hook)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRunWebhook(ctx, hook); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("a second webhook with the URL: %v", err)
	}
	use("the webhook of the run", false, 1)
	if err := s.UpdateWebhookByID(ctx, repo.ID, id, "https://hooks.example.test/b", 0, domain.WebhookFormatLegacy, true); err != nil {
		t.Fatal(err)
	}
	if u, err := s.LockWebhookUse(ctx, id); err != nil || u.Revision != 2 || u.RepoID != repo.ID {
		t.Errorf("webhook = %+v, %v", u, err)
	}
	if err := s.DeleteRunWebhook(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LockWebhookUse(ctx, id); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("a removed webhook: %v", err)
	}
	use("without the webhook", false, 1)
	if _, err := s.CreateWebhook(ctx, repo.ID, "https://hooks.example.test/c", 0, domain.WebhookFormatLegacy, true); err != nil {
		t.Fatal(err)
	}
	use("another webhook", true, 1)
	if err := s.DeleteRepoByName(ctx, name); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LockRepoUse(ctx, repo.ID); !errors.Is(err, domain.ErrRepoNotFound) {
		t.Errorf("a removed repository: %v", err)
	}
}
