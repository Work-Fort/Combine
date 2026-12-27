package cmd

import (
	"context"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
)

// newGrants connects the access to repositories on a forge that people give.
func newGrants(cfg *config.Config, store domain.Store, creds *credentials.Service, gate *delegation.Gate, be *backend.Backend, issuer string, logger *log.Logger) *grants.Service {
	origins := make(map[string]string)
	for name, p := range credentialProviders {
		origins[name] = p.Origin
	}
	return grants.New(grants.Config{
		Store: store, Credentials: creds, Gate: gate, Leads: ProjectLeads(cfg, store), Forge: be.PersonForge, Public: be.PublicForge,
		Git: credentialGit(cfg, logger), Network: be.GitNetwork, Origins: origins, Issuer: issuer,
	})
}

// watchGrants ends the access that is over, in the background. It returns what stops
// that.
func watchGrants(ctx context.Context, g *grants.Service) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.Watch(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}
