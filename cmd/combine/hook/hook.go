package hook

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"charm.land/log/v2"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/cmd"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

var (
	// ErrInternalServerError indicates that an internal server error occurred.
	ErrInternalServerError = errors.New("internal server error")

	// Deprecated: this flag is ignored.
	configPath string

	// Command is the hook command.
	Command = &cobra.Command{
		Use:    "hook",
		Short:  "Run git server hooks",
		Long:   "Handles Combine git server hooks.",
		Hidden: true,
		PersistentPreRunE: func(c *cobra.Command, args []string) error {
			if err := cmd.ChainedInitBackendContext(c, args); err != nil {
				logger := log.FromContext(c.Context())
				if logger != nil {
					logger.Error("failed to initialize backend context", "err", err)
				}
				return ErrInternalServerError
			}

			return nil
		},
		PersistentPostRunE: func(c *cobra.Command, args []string) error {
			logger := log.FromContext(c.Context())
			if err := cmd.CloseStoreContext(c, args); err != nil {
				logger.Error("failed to close backend", "err", err)
				return ErrInternalServerError
			}

			return nil
		},
	}

	// Git hooks read the config from the environment, based on
	// $COMBINE_DATA_PATH. We already parse the config when the binary
	// starts, so we don't need to do it again.
	// The --config flag is now deprecated.
	hooksRunE = func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		hks := backend.FromContext(ctx)
		cfg := config.FromContext(ctx)

		// This is set in the server before invoking git-receive-pack/git-upload-pack
		repoName := os.Getenv("COMBINE_REPO_NAME")

		logger := log.FromContext(ctx).With("repo", repoName)

		stdin := cmd.InOrStdin()
		stdout := cmd.OutOrStdout()
		stderr := cmd.ErrOrStderr()

		cmdName := cmd.Name()
		customHookPath := filepath.Join(cfg.DataPath, "hooks", cmdName)

		var buf bytes.Buffer
		opts := make([]domain.HookArg, 0)
		var changes []provisioning.RefChange

		switch cmdName {
		case hooks.PreReceiveHook, hooks.PostReceiveHook:
			scanner := bufio.NewScanner(stdin)
			for scanner.Scan() {
				buf.Write(scanner.Bytes())
				buf.WriteByte('\n')
				fields := strings.Fields(scanner.Text())
				if len(fields) != 3 {
					logger.Error(fmt.Sprintf("invalid %s hook input", cmdName), "input", scanner.Text())
					continue
				}
				opts = append(opts, domain.HookArg{
					OldSha:  fields[0],
					NewSha:  fields[1],
					RefName: fields[2],
				})
				changes = append(changes, provisioning.RefChange{Old: fields[0], New: fields[1], Ref: fields[2]})
			}

			switch cmdName {
			case hooks.PreReceiveHook:
				first, err := checkPreReceivePolicy(ctx, cfg, repoName, opts, stderr)
				if err != nil {
					return err
				}
				if err := enforceTrunkProtection(ctx, hks, repoName, opts, stderr); err != nil {
					return err
				}
				if err := enforceMergeCeiling(ctx, hks, repoName, opts, stderr); err != nil {
					return err
				}
				// Last, because a push that is refused is not a use.
				if err := beginPush(ctx, repoName, changes, first, stderr); err != nil {
					return err
				}
				hks.PreReceive(ctx, stdout, stderr, repoName, opts)
			case hooks.PostReceiveHook:
				if id := pushedRepoID(); id != 0 {
					if err := domain.StoreFromContext(ctx).FinishFirstPush(ctx, id); err != nil {
						logger.Error("cannot record that the repository was started", "err", err)
					}
				}
				hks.PostReceive(ctx, stdout, stderr, repoName, opts)
			}
		case hooks.UpdateHook:
			if len(args) != 3 {
				logger.Error("invalid update hook input", "input", args)
				break
			}

			hks.Update(ctx, stdout, stderr, repoName, domain.HookArg{
				RefName: args[0],
				OldSha:  args[1],
				NewSha:  args[2],
			})
		case hooks.PostUpdateHook:
			hks.PostUpdate(ctx, stdout, stderr, repoName, args...)
		}

		// Custom hooks
		if stat, err := os.Stat(customHookPath); err == nil && !stat.IsDir() && stat.Mode()&0o111 != 0 {
			// If the custom hook is executable, run it
			if err := runCommand(ctx, &buf, stdout, stderr, customHookPath, args...); err != nil {
				logger.Error("failed to run custom hook", "err", err)
			}
		}

		return nil
	}

	preReceiveCmd = &cobra.Command{
		Use:   "pre-receive",
		Short: "Run git pre-receive hook",
		RunE:  hooksRunE,
	}

	updateCmd = &cobra.Command{
		Use:   "update",
		Short: "Run git update hook",
		Args:  cobra.ExactArgs(3),
		RunE:  hooksRunE,
	}

	postReceiveCmd = &cobra.Command{
		Use:   "post-receive",
		Short: "Run git post-receive hook",
		RunE:  hooksRunE,
	}

	postUpdateCmd = &cobra.Command{
		Use:   "post-update",
		Short: "Run git post-update hook",
		RunE:  hooksRunE,
	}
)

func init() {
	Command.PersistentFlags().StringVar(&configPath, "config", "", "path to config file (deprecated)")
	Command.AddCommand(
		preReceiveCmd,
		updateCmd,
		postReceiveCmd,
		postUpdateCmd,
	)
}

func runCommand(ctx context.Context, in io.Reader, out, err io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = err
	return cmd.Run()
}

// pushedRepoID returns the ID of the repository that the server started the push
// for, or 0 if it didn't say.
func pushedRepoID() int64 {
	id, _ := strconv.ParseInt(os.Getenv(domain.PushRepoIDEnv), 10, 64)
	return id
}

// beginPush records the push as a use of the repository, in the same step that
// makes sure that no cleanup removed it. If the push is only allowed as the first
// one, that right is used up here.
func beginPush(ctx context.Context, repoName string, changes []provisioning.RefChange, first bool, stderr io.Writer) error {
	id := pushedRepoID()
	if id == 0 {
		repo, err := domain.StoreFromContext(ctx).GetRepoByName(ctx, repoName)
		if err != nil {
			fmt.Fprintf(stderr, "cannot push to %s: the repository is gone\n", repoName)
			return err
		}
		id = repo.ID
	}
	err := provisioning.PushesFromContext(ctx).Begin(ctx, id, repoName, changes, first)
	switch {
	case errors.Is(err, domain.ErrRepoNotFound):
		fmt.Fprintf(stderr, "cannot push to %s: the repository is gone\n", repoName)
	case errors.Is(err, domain.ErrFirstPush):
		fmt.Fprintf(stderr, "policy denied: cannot push to %s: %v\n", repoName, err)
	case err != nil:
		fmt.Fprintf(stderr, "cannot push to %s now, try again\n", repoName)
	}
	return err
}

// checkPreReceivePolicy refuses the push if the policy doesn't allow all of it.
// first is set if it is allowed only as the first push of a new repository by the
// person that it was created for: then beginPush must agree.
func checkPreReceivePolicy(ctx context.Context, cfg *config.Config, repoName string, opts []domain.HookArg, stderr io.Writer) (first bool, err error) {
	var file func() (*policy.Policy, error)
	if cfg.PolicyFile != "" {
		file = func() (*policy.Policy, error) { return policy.LoadFile(cfg.PolicyFile) }
	}
	snap, err := policy.Resolve(ctx, domain.StoreFromContext(ctx), file, policy.Bootstrap{Admins: cfg.BootstrapAdmins, SuperAdmins: cfg.BootstrapSuperAdmins, HiveTeams: cfg.Hive.URL != "", RepoDir: filepath.Join(cfg.DataPath, "repos"), Leads: cmd.ProjectLeads(cfg, domain.StoreFromContext(ctx))})
	if err != nil {
		fmt.Fprintf(stderr, "policy load error: %v\n", err)
		return false, err
	}
	pol := snap.Policy
	if pol == nil {
		return false, nil
	}
	username := os.Getenv("COMBINE_USERNAME")
	id := auth.Identity{
		Subject:   os.Getenv("COMBINE_AUTH_SUBJECT"),
		Username:  username,
		NameTrust: auth.NameTrust(os.Getenv("COMBINE_AUTH_NAME_TRUST")),
		Groups:    splitComma(os.Getenv("COMBINE_AUTH_GROUPS")),
		Scopes:    splitComma(os.Getenv("COMBINE_AUTH_SCOPES")),
		Principal: domain.Principal{
			Kind: os.Getenv("COMBINE_AUTH_PRINCIPAL_KIND"),
			ID:   os.Getenv("COMBINE_AUTH_PRINCIPAL_ID"),
		},
	}
	if domain.HookCallerFrom(os.Getenv).Person {
		id.AuthMethod, id.Type = domain.AuthMethodOIDC, domain.IdentityTypeUser
	}
	caller := policy.CallerOf(id)
	caller.Human = os.Getenv("COMBINE_AUTH_HUMAN") == "true"

	for _, opt := range opts {
		allowed, err := pol.DecideRef(caller, repoName, opt.RefName)
		if err != nil {
			fmt.Fprintf(stderr, "cannot decide whether %q may push %s to %s: %v\n", username, opt.RefName, repoName, err)
			return false, fmt.Errorf("policy undecided on push to %s: %w", opt.RefName, err)
		}
		if !allowed {
			reason := ""
			if repoID := pushedRepoID(); repoID != 0 && len(opts) == 1 &&
				provisioning.IsFirstPush([]provisioning.RefChange{{Ref: opt.RefName, Old: opt.OldSha, New: opt.NewSha}}) {
				pushes := provisioning.PushesFromContext(ctx)
				if pushes.MayStart(ctx, id, repoID) {
					return true, nil
				}
				if pushes.MustSignIn(ctx, id, repoID) {
					reason = ": make the first push into this repository over HTTPS with your OIDC token, not with a key"
				}
			}
			if !strings.HasPrefix(opt.RefName, "refs/heads/") && pol.Allows(caller, "repo:write", repoName, "") {
				reason = ": the rules that give repo:write are limited to branches and do not cover tags or other refs"
			}
			fmt.Fprintf(stderr, "policy denied: %q cannot push %s to %s%s\n", username, opt.RefName, repoName, reason)
			return false, fmt.Errorf("policy denied push to %s", opt.RefName)
		}
	}
	return false, nil
}

func enforceTrunkProtection(ctx context.Context, be *backend.Backend, repoName string, opts []domain.HookArg, stderr io.Writer) error {
	if be == nil || repoName == "" {
		return nil
	}
	repo, err := be.Repository(ctx, repoName)
	if err != nil || repo.UpstreamURL == "" || repo.UpstreamAllowTrunkPush {
		return nil
	}
	for _, opt := range opts {
		if !strings.HasPrefix(opt.RefName, "refs/heads/") {
			continue
		}
		branch := strings.TrimPrefix(opt.RefName, "refs/heads/")
		if be.IsProtectedTrunkBranch(ctx, repo, branch) {
			fmt.Fprintf(stderr, "trunk protection: branch %q tracks upstream %s; push to a feature branch and use `combine repos publish` instead\n", branch, repo.UpstreamURL)
			return fmt.Errorf("trunk branch %q is protected by upstream sync", branch)
		}
	}
	return nil
}

// enforceMergeCeiling refuses the whole push if the merge policy of the
// repository doesn't allow one of its changes, or can't be read.
//
// A repository that isn't in the database is refused too. The hook only has the
// name that the push started with. If an unknown name were let through, a slow
// push could get past the policy: start it, rename the repository meanwhile, and
// the hook would find no policy under the old name.
func enforceMergeCeiling(ctx context.Context, be *backend.Backend, repoName string, opts []domain.HookArg, stderr io.Writer) error {
	caller := domain.HookCallerFrom(os.Getenv)
	for _, opt := range opts {
		if err := be.CheckPush(ctx, repoName, opt.RefName, caller); err != nil {
			fmt.Fprintf(stderr, "merge policy: cannot push %s to %s: %v\n", opt.RefName, repoName, err)
			return fmt.Errorf("merge policy refused push to %s: %w", opt.RefName, err)
		}
	}
	return nil
}

func splitComma(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
