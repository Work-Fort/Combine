package runtime

import (
	"fmt"
	"path/filepath"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/transfers"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/revisionfiles"
	"github.com/Work-Fort/Combine/internal/infra/revisionsource"
)

// newTransfers connects exact-revision transfers to the configured Forts. Without any,
// nothing can be offered or imported.
func newTransfers(cfg *config.Config, store domain.Store, be *backend.Backend) (*transfers.Service, error) {
	t := cfg.Transfer
	sources, err := revisionsource.New(revisionsource.Config{
		Sources: t.Sources, Identities: t.SourceIdentities, CertFile: t.Cert, KeyFile: t.Key, CACertFile: t.CACert,
	})
	if err != nil {
		return nil, fmt.Errorf("configure transfers: %w", err)
	}
	if t.FortID == "" && len(t.Sources)+len(t.Recipients) > 0 {
		return nil, fmt.Errorf("configure transfers: --transfer-fort-id is required")
	}
	repos := git.NewRepositories(filepath.Join(cfg.DataPath, "repos"))
	return transfers.New(transfers.Config{
		Store: store, Repos: repos, Branches: be, Sources: sources, Files: revisionfiles.Files{DataPath: cfg.DataPath, RepoDir: repos.Path},
		FortID: t.FortID, Recipients: t.Recipients, Limits: domain.DefaultTransferLimits(),
	}), nil
}
