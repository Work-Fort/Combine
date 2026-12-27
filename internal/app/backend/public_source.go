package backend

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// PublicSourceAccess is how sources of others may be read, without any credential.
func (d *Backend) PublicSourceAccess() domain.SourceAccess {
	return domain.SourceAccess{Check: d.checkPublicSource, Resolver: d.cfg.Ports.Resolver, AllowPrivate: d.cfg.UpstreamAllowPrivate}
}

// checkPublicSource checks an address like that of an upstream, but allows only
// HTTPS. It never reads a token.
func (d *Backend) checkPublicSource(ctx context.Context, rawURL string) (domain.UpstreamNetwork, error) {
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: a public source needs an HTTPS URL without credentials and parameters", ErrUpstreamValidation)
	}
	conn, err := d.connectUpstream(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	return conn.net, nil
}

// PublicForgeRepo asks a known forge about a repository like somebody who isn't
// signed in. It returns domain.ErrUnsupported for other servers.
func (d *Backend) PublicForgeRepo(ctx context.Context, rawURL string) (*domain.ForgeRepoInfo, error) {
	ref, ok := domain.ForgeRepoFromURL(rawURL)
	if !ok {
		return nil, domain.Unsupported("this server", "asking about a repository")
	}
	adapter, err := d.forgeAdapter(ref)
	if err != nil {
		return nil, err
	}
	env := d.forgeEnv()
	env.Token = func(context.Context, domain.ForgeRepoRef, string) (string, error) { return "", nil }
	// Not the shared one, which has tokens and remembers what they showed.
	f, err := adapter.NewForge(env)
	if err != nil {
		return nil, err
	}
	return f.GetRepo(ctx, ref)
}

// PersonalForge returns a forge that sends this token and no other one. Nothing of the
// server's own access is in it, and nobody else gets it.
func (d *Backend) PersonalForge(provider string, token domain.ForgeToken) (domain.Forge, error) {
	adapter := d.cfg.ForgeAdapters[provider]
	if adapter == nil {
		return nil, domain.Unsupported(provider, "asking with the token of a person")
	}
	if token.Reveal() == "" {
		return nil, domain.ErrForgeAccessDenied // never an anonymous request instead
	}
	env := d.forgeEnv()
	env.Token = func(context.Context, domain.ForgeRepoRef, string) (string, error) { return token.Reveal(), nil }
	return adapter.NewForge(env)
}
