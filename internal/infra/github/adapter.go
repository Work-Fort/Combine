package github

import (
	"context"
	"errors"
	"net/http"

	"github.com/Work-Fort/Combine/internal/domain"
)

// apiHost is the host of DefaultBaseURL, which github.com implies.
const apiHost = "api.github.com"

// Adapter is the domain.ForgeAdapter of GitHub.
type Adapter struct {
	// APIURL overrides DefaultBaseURL if set.
	APIURL string
	// NewTransport returns a transport with connections of its own that follows
	// the network settings and refuses private addresses. It is required.
	NewTransport func(env domain.ForgeEnv) http.RoundTripper
}

var _ domain.ForgeAdapter = Adapter{}

// config returns the client configuration and the token source for env.
func (a Adapter) config(env domain.ForgeEnv) (Config, TokenSource, error) {
	if a.NewTransport == nil {
		return Config{}, nil, errors.New("the GitHub adapter has no transport")
	}
	cfg := Config{BaseURL: a.APIURL, Now: env.Now}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	if err := env.CheckAPI(domain.ForgeAPI{Forge: displayName, URL: cfg.BaseURL, Host: apiHost, WebHost: domain.ForgeHostGitHub}); err != nil {
		return Config{}, nil, err
	}
	cfg.Transport = a.NewTransport(env)
	return cfg, func(ctx context.Context, repo domain.ForgeRepoRef) (string, error) {
		return env.Token(ctx, repo, cfg.BaseURL)
	}, nil
}

// NewForge implements domain.ForgeAdapter.
func (a Adapter) NewForge(env domain.ForgeEnv) (domain.Forge, error) {
	cfg, tokens, err := a.config(env)
	if err != nil {
		return nil, err
	}
	cfg.RetryReads = true
	// Job logs come from other hosts; a transport of their own keeps the
	// API host's connections alive.
	cfg.DownloadTransport = a.NewTransport(env)
	client, err := New(cfg)
	if err != nil {
		return nil, err
	}
	return NewForge(client, tokens), nil
}

// NewEvents implements domain.ForgeAdapter. Failed reads are not retried: the
// next poll does that.
func (a Adapter) NewEvents(env domain.ForgeEnv) (domain.ForgeEvents, error) {
	cfg, tokens, err := a.config(env)
	if err != nil {
		return nil, err
	}
	client, err := New(cfg)
	if err != nil {
		return nil, err
	}
	return &Events{client: client, tokens: tokens}, nil
}
