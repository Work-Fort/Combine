package web

import (
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

// The answer of api_keys.go before it had a Proto type.
type keyResponse struct {
	ID        int64     `json:"id"`
	Key       string    `json:"key"`
	CreatedAt time.Time `json:"created_at"`
}

func TestSSHKeysStayPlain(t *testing.T) {
	samePlainFor(t, func(k *domain.PublicKey) keyResponse {
		return keyResponse{ID: k.ID, Key: k.PublicKey, CreatedAt: k.CreatedAt}
	},
		func(k *domain.PublicKey) *combinev1.UserSshKey { return sshKeyToProto(k) }, &domain.PublicKey{})
}

func TestSSHKeyBodies(t *testing.T) {
	k := newKeyAPI(t, openTestStore(t))
	_, worker := k.create("kazw", "local-worker-1", `"key:manage"`, "")
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJdD7y3aLq454yWBdwLWbieU1ebz9/cu7/QEXn9OIeZJ"
	for _, bad := range []string{"", "null", "{}", `{"key":""}`, `{"key":"nope"}`, `{"key":1}`} {
		k.expect(400, worker, "POST", "/user/keys", bad)
	}
	// As before, unknown fields are ignored.
	added := k.expect(201, worker, "POST", "/user/keys", `{"key":"`+key+` me@host","title":"laptop"}`)
	if listed := k.expect(200, worker, "GET", "/user/keys", ""); listed != "["+added[:len(added)-1]+"]\n" {
		t.Errorf("list = %s, added %s", listed, added)
	}
}
