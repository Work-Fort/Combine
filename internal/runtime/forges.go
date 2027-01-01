package runtime

import (
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/github"
	"github.com/Work-Fort/Combine/internal/infra/outbound"
)

// forgeAdapters returns the forges Combine can talk to, by provider. An empty
// githubAPIURL means GitHub's own.
func forgeAdapters(githubAPIURL string) map[string]domain.ForgeAdapter {
	return map[string]domain.ForgeAdapter{
		domain.ForgeProviderGitHub: github.Adapter{APIURL: githubAPIURL, NewTransport: outbound.NewTransport},
	}
}
