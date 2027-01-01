package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
)

// LoadPolicyFile reads, parses, and validates a policy file from disk.
func LoadPolicyFile(path string) (*policy.Policy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read policy file %s: %w", path, err)
	}
	return policy.Parse(data)
}

// policyBootstrap returns what the configuration says about the policy. leads may
// be nil.
func policyBootstrap(cfg *config.Config, leads domain.ProjectLeadDirectory) policy.Bootstrap {
	return policy.Bootstrap{
		Admins:      cfg.BootstrapAdmins,
		SuperAdmins: cfg.BootstrapSuperAdmins,
		HiveTeams:   cfg.Hive.URL != "",
		Git:         git.NewRepositories(filepath.Join(cfg.DataPath, "repos")),
		Leads:       leads,
	}
}

// ResolvePolicy reads the policy in force anew, for a process without a
// policy.Provider. The settings and the store come from ctx.
func ResolvePolicy(ctx context.Context) (policy.Snapshot, error) {
	cfg, store := config.FromContext(ctx), domain.StoreFromContext(ctx)
	return resolvePolicy(ctx, cfg, store, ProjectLeads(cfg, store))
}

// BootstrapAdmins returns only the administrators that the settings in ctx name.
func BootstrapAdmins(ctx context.Context) policy.Bootstrap {
	cfg := config.FromContext(ctx)
	return policy.Bootstrap{Admins: cfg.BootstrapAdmins, SuperAdmins: cfg.BootstrapSuperAdmins}
}

func resolvePolicy(ctx context.Context, cfg *config.Config, store domain.Store, leads domain.ProjectLeadDirectory) (policy.Snapshot, error) {
	var file func() (*policy.Policy, error)
	if cfg.PolicyFile != "" {
		file = func() (*policy.Policy, error) { return LoadPolicyFile(cfg.PolicyFile) }
	}
	return policy.Resolve(ctx, store, file, policyBootstrap(cfg, leads))
}
