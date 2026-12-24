package web

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
)

// The answers of api_tokens.go before they had Proto types.

type tokenResponse struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	KeyPrefix  string     `json:"key_prefix"`
	Scopes     []string   `json:"scopes"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

type createTokenResponse struct {
	tokenResponse
	Token string `json:"token"`
}

func tokenToResponse(k *domain.APIKey) tokenResponse {
	return tokenResponse{
		ID: k.ID, Name: k.Name, KeyPrefix: k.KeyPrefix, Scopes: k.Scopes, ExpiresAt: k.ExpiresAt, LastUsedAt: k.LastUsedAt,
		RevokedAt: k.RevokedAt, CreatedAt: k.CreatedAt,
	}
}

func TestTokensStayPlain(t *testing.T) {
	empty := &domain.APIKey{Scopes: []string{}}
	samePlainFor(t, tokenToResponse, tokenToProto, empty)
	samePlainFor(t, func(k *domain.APIKey) createTokenResponse { return createTokenResponse{tokenToResponse(k), "cbk_x"} },
		func(k *domain.APIKey) *combinev1.CreateUserTokenResponse { return createdTokenToProto(k, "cbk_x") }, empty)
}

func TestTokenBodies(t *testing.T) {
	k := newKeyAPI(t, openTestStore(t))
	_, worker := k.create("kazw", "local-worker-1", `"key:manage"`, "")
	create := func(body string) (out struct {
		tokenResponse
		Token string `json:"token"`
	},
	) {
		t.Helper()
		if err := json.Unmarshal([]byte(k.expect(201, worker, "POST", "/user/tokens", body)), &out); err != nil || !auth.IsAPIKey(out.Token) {
			t.Fatalf("%s = %+v, %v", body, out, err)
		}
		return out
	}

	for _, bad := range []string{
		"", "null", "{}", `{"name":" "}`, `{"name":"n","scopes":[7]}`,
		`{"name":"n","scopes":["repo:read"],"expires_in_days":0}`, `{"name":"n","scopes":["repo:read"],"expires_in_days":-1}`,
		`{"name":"n","scopes":["repo:read"],"expires_in_days":"soon"}`, `{"name":"n","scopes":["repo:read"],"expires_in_days":99999999999}`,
	} {
		k.expect(400, worker, "POST", "/user/tokens", bad)
	}
	var tokens []string
	for _, body := range []string{`{"name":"n","scopes":["repo:read"]}`, `{"name":"n","scopes":["repo:read"],"expires_in_days":null}`} {
		got := create(body)
		if got.ExpiresAt != nil {
			t.Errorf("%s expires at %s", body, got.ExpiresAt)
		}
		tokens = append(tokens, got.Token)
	}
	// Keys in another case count, as before: ignoring them would widen the token.
	for _, body := range []string{`{"name":"n","scopes":["repo:read"],"expires_in_days":7}`, `{"Name":"n","Scopes":["repo:read"],"Expires_In_Days":7}`} {
		got := create(body)
		if got.ExpiresAt == nil || time.Until(*got.ExpiresAt).Round(time.Hour) != 7*24*time.Hour || len(got.Scopes) != 1 {
			t.Errorf("%s = %+v", body, got)
		}
		tokens = append(tokens, got.Token)
	}

	// A token is sent once, and never logged.
	listed := k.expect(200, worker, "GET", "/user/tokens", "")
	if strings.Contains(listed, `"token"`) || !strings.Contains(listed, `"key_prefix"`) {
		t.Errorf("list = %s", listed)
	}
	for _, token := range tokens {
		if strings.Contains(listed, token) || strings.Contains(k.log.String(), token) {
			t.Error("a token is listed or logged")
		}
	}
}
