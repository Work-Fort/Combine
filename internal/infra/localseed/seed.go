// Package localseed sets up a new server for local WorkFort mode from the seed
// file (workfort.local-seed/v1) that Pylon writes for each service.
//
// The file holds plaintext keys, so errors and logs never quote any of it. They
// only name the field at fault.
package localseed

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"
	"unicode"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

const (
	// Schema is the only supported seed version.
	Schema = "workfort.local-seed/v1"
	// DefaultPath is where the seed volume is mounted.
	DefaultPath = "/seed/seed.json"

	service  = "combine"
	maxBytes = 1 << 20

	roleSuperAdmin  = "super_admin"
	roleAdmin       = "admin"
	roleLocalWorker = "local-worker"
	// roleAppGateway is for the service that serves hosted web apps to users.
	roleAppGateway = "app-gateway"
	// roleAppGatewayOld is the deprecated name of roleAppGateway.
	roleAppGatewayOld = "arcade-gateway"
)

var keyPattern = regexp.MustCompile(`^cbk_[A-Za-z0-9_-]{43,}$`)

// seed holds the fields that Combine uses.
type seed struct {
	Schema  string `json:"schema"`
	Service string `json:"service"`
	// Update marks a file that adds one app gateway to a server that is already
	// set up. It needs no fields but schema, service and identities.
	Update bool `json:"update"`
	OIDC   struct {
		Issuer   string `json:"issuer"`
		JWKSURL  string `json:"jwks_url"`
		Audience string `json:"audience"`
	} `json:"oidc"`
	Human struct {
		Sub         string `json:"sub"`
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Role        string `json:"role"`
	} `json:"human"`
	Identities   []seedIdentity `json:"identities"`
	WorkerPolicy struct {
		PrincipalPrefix string `json:"principal_prefix"`
		Role            string `json:"role"`
	} `json:"worker_policy"`
}

type seedIdentity struct {
	Username    string   `json:"username"`
	Type        string   `json:"type"`
	DisplayName string   `json:"display_name"`
	Role        string   `json:"role"`
	Keys        []string `json:"keys"`
}

// load reads the seed at path without checking its fields. The error wraps
// fs.ErrNotExist if there is none.
func load(path string) (*seed, error) {
	// O_NONBLOCK keeps a named pipe from blocking the start.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint: errcheck

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("mode is %04o, but the group and others must have no access", perm)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("larger than %d bytes", maxBytes)
	}

	var s seed
	if err := json.Unmarshal(data, &s); err != nil {
		// The decoder's own message may quote the file.
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return nil, errors.New("a field has the wrong JSON type")
		}
		return nil, errors.New("not valid JSON")
	}
	return &s, nil
}

func isAppGateway(role string) bool { return role == roleAppGateway || role == roleAppGatewayOld }

func (s *seed) validateHeader() error {
	if s.Schema != Schema {
		return fmt.Errorf("schema must be %q", Schema)
	}
	if s.Service != service {
		return fmt.Errorf("service must be %q", service)
	}
	return nil
}

// validateUpdate checks the fields that an update uses.
func (s *seed) validateUpdate() error {
	if err := s.validateHeader(); err != nil {
		return err
	}
	if len(s.Identities) != 1 {
		return errors.New("an update must have exactly one identity")
	}
	ident := s.Identities[0]
	switch {
	case utils.ValidateUsername(ident.Username) != nil:
		return errors.New("identities[0].username is missing or invalid")
	case ident.Type != domain.IdentityTypeService:
		return fmt.Errorf("identities[0].type must be %q", domain.IdentityTypeService)
	case !isAppGateway(ident.Role):
		return fmt.Errorf("identities[0].role must be %q in an update", roleAppGateway)
	case len(ident.Keys) != 1:
		return errors.New("identities[0] must have exactly one key in an update")
	case !keyPattern.MatchString(ident.Keys[0]):
		return errors.New("identities[0].keys[0] is not a valid cbk_ key")
	}
	return nil
}

// validate checks a seed for the first start.
func (s *seed) validate() error {
	if err := s.validateHeader(); err != nil {
		return err
	}
	if err := checkOIDC(domain.LocalOIDC{Issuer: s.OIDC.Issuer, JWKSURL: s.OIDC.JWKSURL, Audience: s.OIDC.Audience}); err != nil {
		return err
	}

	// The subject is used as a policy principal.
	sub := s.Human.Sub
	if sub == "" || strings.Contains(sub, "*") || strings.ContainsFunc(sub, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) ||
		strings.HasPrefix(sub, "team:") || strings.HasPrefix(sub, "group:") {
		return errors.New("human.sub is missing or invalid")
	}
	if utils.ValidateUsername(s.Human.Username) != nil {
		return errors.New("human.username is missing or invalid")
	}
	if s.Human.Role != roleSuperAdmin {
		return fmt.Errorf("human.role must be %q", roleSuperAdmin)
	}
	prefix := s.WorkerPolicy.PrincipalPrefix
	if utils.ValidateUsername(prefix) != nil {
		return errors.New("worker_policy.principal_prefix is missing or invalid")
	}
	if s.WorkerPolicy.Role != roleLocalWorker {
		return fmt.Errorf("worker_policy.role must be %q", roleLocalWorker)
	}

	if s.Identities == nil {
		return errors.New("identities is missing")
	}
	// Subjects and usernames are matched alike, so they share a namespace.
	names := map[string]bool{sub: true, s.Human.Username: true}
	keys := map[string]bool{}
	for i, ident := range s.Identities {
		field := fmt.Sprintf("identities[%d]", i)
		if utils.ValidateUsername(ident.Username) != nil {
			return fmt.Errorf("%s.username is missing or invalid", field)
		}
		if names[ident.Username] {
			return fmt.Errorf("%s.username is a duplicate", field)
		}
		names[ident.Username] = true
		if ident.Type != domain.IdentityTypeService && ident.Type != domain.IdentityTypeAgent {
			return fmt.Errorf("%s.type must be %q or %q", field, domain.IdentityTypeService, domain.IdentityTypeAgent)
		}
		switch ident.Role {
		case roleAdmin:
			// It would get the workers' rights on top of its own.
			if strings.HasPrefix(ident.Username, prefix) {
				return fmt.Errorf("%s.username must not start with worker_policy.principal_prefix", field)
			}
		case roleAppGateway, roleAppGatewayOld:
			if ident.Type != domain.IdentityTypeService {
				return fmt.Errorf("%s.type must be %q for this role", field, domain.IdentityTypeService)
			}
			if strings.HasPrefix(ident.Username, prefix) {
				return fmt.Errorf("%s.username must not start with worker_policy.principal_prefix", field)
			}
		case roleLocalWorker:
		default:
			return fmt.Errorf("%s.role must be %q, %q or %q", field, roleAdmin, roleLocalWorker, roleAppGateway)
		}
		for j, key := range ident.Keys {
			if !keyPattern.MatchString(key) {
				return fmt.Errorf("%s.keys[%d] is not a valid cbk_ key", field, j)
			}
			if keys[key] {
				return fmt.Errorf("%s.keys[%d] is a duplicate", field, j)
			}
			keys[key] = true
		}
	}
	return nil
}

// checkOIDC verifies that o is complete.
func checkOIDC(o domain.LocalOIDC) error {
	if auth.CheckHTTPURL(o.Issuer) != nil {
		return errors.New("oidc.issuer must be an http or https URL")
	}
	if auth.CheckHTTPURL(o.JWKSURL) != nil {
		return errors.New("oidc.jwks_url must be an http or https URL")
	}
	if o.Audience == "" || strings.TrimSpace(o.Audience) != o.Audience {
		return errors.New("oidc.audience is missing or invalid")
	}
	return nil
}
