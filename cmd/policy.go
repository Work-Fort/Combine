package cmd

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
// policy.Provider.
func ResolvePolicy(ctx context.Context, cfg *config.Config, store domain.Store) (policy.Snapshot, error) {
	return resolvePolicy(ctx, cfg, store, ProjectLeads(cfg, store))
}

func resolvePolicy(ctx context.Context, cfg *config.Config, store domain.Store, leads domain.ProjectLeadDirectory) (policy.Snapshot, error) {
	var file func() (*policy.Policy, error)
	if cfg.PolicyFile != "" {
		file = func() (*policy.Policy, error) { return LoadPolicyFile(cfg.PolicyFile) }
	}
	return policy.Resolve(ctx, store, file, policyBootstrap(cfg, leads))
}
