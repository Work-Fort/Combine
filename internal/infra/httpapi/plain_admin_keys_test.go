package web

import (
	"strconv"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

// The answers of api_admin_keys.go before they had Proto types.

type apiKeyResponse struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Principal string     `json:"principal"`
	KeyPrefix string     `json:"key_prefix"`
	Scopes    []string   `json:"scopes"`
	ExpiresAt *time.Time `json:"expires_at"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

type createAPIKeyResponse struct {
	apiKeyResponse
	Key string `json:"key"`
}

func toAPIKeyResponse(k *domain.APIKey, owner *domain.Identity) apiKeyResponse {
	return apiKeyResponse{
		ID: strconv.FormatInt(k.ID, 10), Name: k.Name, Principal: owner.Username, KeyPrefix: k.KeyPrefix, Scopes: k.Scopes,
		ExpiresAt: k.ExpiresAt, CreatedAt: k.CreatedAt, RevokedAt: k.RevokedAt,
	}
}

func TestAdminAPIKeysStayPlain(t *testing.T) {
	owner, empty := &domain.Identity{Username: "robot"}, &domain.APIKey{Scopes: []string{}}
	samePlainFor(t, func(k *domain.APIKey) apiKeyResponse { return toAPIKeyResponse(k, owner) },
		func(k *domain.APIKey) *combinev1.CombineApiKey { return apiKeyToProto(k, owner) }, empty)
	samePlainFor(t, func(k *domain.APIKey) createAPIKeyResponse {
		return createAPIKeyResponse{toAPIKeyResponse(k, owner), "cbk_x"}
	},
		func(k *domain.APIKey) *combinev1.CreateCombineApiKeyResponse {
			return createdAPIKeyToProto(k, owner, "cbk_x")
		}, empty)
}

func TestAdminAPIKeyBodies(t *testing.T) {
	k := newKeyAPI(t, openTestStore(t))
	const good = `{"name":"n","principal":"local-worker-1","scopes":["repo:read"]`
	for _, bad := range []string{
		"", "null", "{}", good + `,"expires":"2099-01-01T00:00:00Z"}`, good + `,"expiresAt":"2099-01-01T00:00:00Z"}`, good + `,"id":"7"}`,
	} {
		k.expect(400, "kazw", "POST", "/api-keys", bad)
	}
	if got := k.expect(200, "kazw", "GET", "/api-keys?principal=local-worker-1", ""); got != "[]\n" {
		t.Errorf("a refused body made a key: %s", got)
	}
	k.create("kazw", "local-worker-1", `"repo:read"`, `,"Expires_At":"2099-01-01T02:00:00+02:00"`)
	if got := k.expect(200, "kazw", "GET", "/api-keys?principal=local-worker-1", ""); !strings.Contains(got, `"expires_at":"2099-01-01T00:00:00Z"`) || strings.Contains(got, `"key":`) {
		t.Errorf("list = %s", got)
	}
}
