package cmd

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/spf13/cobra"
	gossh "golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/accesslog"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	git "github.com/Work-Fort/Combine/internal/infra/gitutil"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/repofiles"
	"github.com/Work-Fort/Combine/internal/infra/sshutils"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

var (
	uploadPackCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "upload_pack_total",
		Help:      "The total number of git-upload-pack requests",
	}, []string{"repo"})

	receivePackCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "receive_pack_total",
		Help:      "The total number of git-receive-pack requests",
	}, []string{"repo"})

	uploadArchiveCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "upload_archive_total",
		Help:      "The total number of git-upload-archive requests",
	}, []string{"repo"})

	lfsAuthenticateCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "lfs_authenticate_total",
		Help:      "The total number of git-lfs-authenticate requests",
	}, []string{"repo", "operation"})

	lfsTransferCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "lfs_transfer_total",
		Help:      "The total number of git-lfs-transfer requests",
	}, []string{"repo", "operation"})

	uploadPackSeconds = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "upload_pack_seconds_total",
		Help:      "The total time spent on git-upload-pack requests",
	}, []string{"repo"})

	receivePackSeconds = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "receive_pack_seconds_total",
		Help:      "The total time spent on git-receive-pack requests",
	}, []string{"repo"})

	uploadArchiveSeconds = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "upload_archive_seconds_total",
		Help:      "The total time spent on git-upload-archive requests",
	}, []string{"repo"})

	lfsAuthenticateSeconds = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "lfs_authenticate_seconds_total",
		Help:      "The total time spent on git-lfs-authenticate requests",
	}, []string{"repo", "operation"})

	lfsTransferSeconds = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "lfs_transfer_seconds_total",
		Help:      "The total time spent on git-lfs-transfer requests",
	}, []string{"repo", "operation"})

	createRepoCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "ssh",
		Name:      "create_repo_total",
		Help:      "The total number of create repo requests",
	}, []string{"repo"})
)

// GitUploadPackCommand returns a cobra command for git-upload-pack.
func GitUploadPackCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "git-upload-pack REPO",
		Short:  "Git upload pack",
		Args:   cobra.ExactArgs(1),
		Hidden: true,
		RunE:   recordGitRunE,
	}

	return cmd
}

// GitUploadArchiveCommand returns a cobra command for git-upload-archive.
func GitUploadArchiveCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "git-upload-archive REPO",
		Short:  "Git upload archive",
		Args:   cobra.ExactArgs(1),
		Hidden: true,
		RunE:   recordGitRunE,
	}

	return cmd
}

// GitReceivePackCommand returns a cobra command for git-receive-pack.
func GitReceivePackCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "git-receive-pack REPO",
		Short:  "Git receive pack",
		Args:   cobra.ExactArgs(1),
		Hidden: true,
		RunE:   recordGitRunE,
	}

	return cmd
}

// GitLFSAuthenticateCommand returns a cobra command for git-lfs-authenticate.
func GitLFSAuthenticateCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "git-lfs-authenticate REPO OPERATION",
		Short:  "Git LFS authenticate",
		Args:   cobra.ExactArgs(2),
		Hidden: true,
		RunE:   recordGitRunE,
	}

	return cmd
}

// GitLFSTransfer returns a cobra command for git-lfs-transfer.
func GitLFSTransfer() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "git-lfs-transfer REPO OPERATION",
		Short:  "Git LFS transfer",
		Args:   cobra.ExactArgs(2),
		Hidden: true,
		RunE:   recordGitRunE,
	}

	return cmd
}

// AccessEntry returns the access log entry for a command line, without an
// operation if it is not a Git or LFS command.
func AccessEntry(ctx context.Context, client net.Addr, args []string) *accesslog.Entry {
	e := &accesslog.Entry{Transport: accesslog.SSH, Client: client.String()}
	if identity := domain.IdentityFromContext(ctx); identity != nil {
		e.User = identity.Username
	} else if pk := sshutils.PublicKeyFromContext(ctx); pk != nil {
		e.Key = gossh.FingerprintSHA256(pk)
	}
	if len(args) > 0 {
		describe(e, args[0], args[1:])
	}
	return e
}

// describe sets the operation and repository of an entry.
func describe(e *accesslog.Entry, command string, args []string) {
	var direction string
	if len(args) > 1 {
		direction = args[1]
	}
	switch git.Service(command) {
	case git.UploadPackService:
		e.Operation = accesslog.Fetch
	case git.ReceivePackService:
		e.Operation = accesslog.Push
	case git.UploadArchiveService:
		e.Operation = accesslog.Archive
	case git.LFSAuthenticateService:
		switch direction {
		case lfs.OperationDownload:
			e.Operation = accesslog.AuthenticateDownload
		case lfs.OperationUpload:
			e.Operation = accesslog.AuthenticateUpload
		default:
			e.Operation = accesslog.Authenticate
		}
	case git.LFSTransferService:
		switch direction {
		case lfs.OperationDownload:
			e.Operation = accesslog.TransferDownload
		case lfs.OperationUpload:
			e.Operation = accesslog.TransferUpload
		default:
			e.Operation = accesslog.Transfer
		}
	default:
		return
	}
	if len(args) > 0 {
		e.Repo = utils.SanitizeRepo(args[0])
	}
}

// recordGitRunE runs a Git or LFS command and completes its access log entry.
func recordGitRunE(cmd *cobra.Command, args []string) error {
	entry := accesslog.FromContext(cmd.Context())
	if entry != nil {
		// Options may come before the command, so only cobra knows which one runs.
		describe(entry, cmd.Name(), args)
	}
	err := gitRunE(cmd, args)
	if err != nil && !errors.Is(err, git.ErrNotAuthed) && !errors.Is(err, git.ErrInvalidRepo) && !errors.Is(err, git.ErrInvalidRequest) {
		entry.Fail()
	}
	return err
}

func gitRunE(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	cfg := config.FromContext(ctx)
	be := backend.FromContext(ctx)
	logger := log.FromContext(ctx)
	start := time.Now()

	// repo should be in the form of "repo.git"
	name := utils.SanitizeRepo(args[0])
	pk := sshutils.PublicKeyFromContext(ctx)
	ak := sshutils.MarshalAuthorizedKey(pk)
	identity := domain.IdentityFromContext(ctx)
	// Check access level: when policy-file is active, evaluate HuJSON policy;
	// otherwise use identity/public-key DB + admin key checks.
	var accessLevel domain.AccessLevel
	// One snapshot for the whole command.
	pol := policy.ActiveFromContext(ctx)
	authID, hasAuth := auth.IdentityFromContext(ctx)
	if pol != nil {
		if hasAuth {
			switch {
			case pol.Allows(policy.CallerOf(authID), "repo:admin", name, ""):
				accessLevel = domain.AdminAccess
			case pol.Allows(policy.CallerOf(authID), "repo:write", name, ""):
				accessLevel = domain.ReadWriteAccess
			case pol.Allows(policy.CallerOf(authID), "repo:read", name, ""):
				accessLevel = domain.ReadOnlyAccess
			default:
				accessLevel = domain.NoAccess
			}
		}
	} else if identity != nil {
		accessLevel = be.AccessLevelForIdentity(ctx, name, identity)
		if pk != nil {
			if pkAccess := be.AccessLevelByPublicKey(ctx, name, pk); pkAccess > accessLevel {
				accessLevel = pkAccess
			}
		}
	} else if pk != nil {
		accessLevel = be.AccessLevelByPublicKey(ctx, name, pk)
	} else {
		accessLevel = be.AccessLevelForIdentity(ctx, name, nil)
	}
	// git bare repositories should end in ".git"
	repoDir := name + ".git"
	reposDir := filepath.Join(cfg.DataPath, "repos")
	if err := git.EnsureWithin(reposDir, repoDir); err != nil {
		return err
	}

	// Set repo in context
	repo, _ := be.Repository(ctx, name)
	ctx = domain.WithRepoContext(ctx, repo)

	// Environment variables to pass down to git hooks.
	envs := []string{
		"COMBINE_REPO_NAME=" + name,
		"COMBINE_REPO_PATH=" + filepath.Join(reposDir, repoDir),
		"COMBINE_PUBLIC_KEY=" + ak,
		"COMBINE_LOG_PATH=" + filepath.Join(cfg.DataPath, "log", "hooks.log"),
		hooks.PersonEnv + "=" + strconv.FormatBool(backend.CallerIsPerson(ctx)),
	}

	if identity != nil {
		envs = append(envs,
			"COMBINE_USERNAME="+identity.Username,
		)
	}
	if hasAuth {
		envs = append(envs,
			"COMBINE_AUTH_SUBJECT="+authID.Subject,
			"COMBINE_AUTH_NAME_TRUST="+string(authID.NameTrust),
			"COMBINE_AUTH_GROUPS="+strings.Join(authID.Groups, ","),
			"COMBINE_AUTH_SCOPES="+strings.Join(authID.Scopes, ","),
			"COMBINE_AUTH_HUMAN="+strconv.FormatBool(authID.IsHuman()),
			"COMBINE_AUTH_PRINCIPAL_KIND="+authID.Principal.Kind,
			"COMBINE_AUTH_PRINCIPAL_ID="+authID.Principal.ID,
		)
	}

	envs = append(envs, cfg.Environ()...)

	// Add GIT_PROTOCOL from session.
	if sess := sshutils.SessionFromContext(ctx); sess != nil {
		for _, env := range sess.Environ() {
			if strings.HasPrefix(env, "GIT_PROTOCOL=") {
				envs = append(envs, env)
				break
			}
		}
	}

	repoPath := filepath.Join(reposDir, repoDir)
	service := git.Service(cmd.Name())
	stdin := cmd.InOrStdin()
	stdout := cmd.OutOrStdout()
	stderr := cmd.ErrOrStderr()
	scmd := git.ServiceCommand{
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
		Env:    envs,
		Dir:    repoPath,
	}

	// Without a policy, a missing repository gets this answer too, so that private
	// names don't show. A policy already refuses both the same way.
	errUnreadable := git.ErrInvalidRepo
	if pol != nil {
		errUnreadable = git.ErrNotAuthed
	}

	switch service {
	case git.ReceivePackService:
		receivePackCounter.WithLabelValues(name).Inc()
		defer func() {
			receivePackSeconds.WithLabelValues(name).Add(time.Since(start).Seconds())
		}()
		if accessLevel < domain.ReadWriteAccess && hasAuth && repo != nil &&
			provisioning.NewPushes(domain.StoreFromContext(ctx), repofiles.New(cfg.DataPath), cfg.OIDC.TokenIssuer()).MayStart(ctx, pol, policy.CallerOf(authID), repo.ID) {
			// The hook checks that it is only this one push.
			accessLevel = domain.ReadWriteAccess
		}
		if accessLevel < domain.ReadWriteAccess {
			return git.ErrNotAuthed
		}
		if repo != nil {
			scmd.Env = append(scmd.Env, hooks.RepoIDEnv+"="+strconv.FormatInt(repo.ID, 10))
		}
		if repo == nil {
			if pol != nil {
				if !hasAuth || !pol.Allows(policy.CallerOf(authID), "repo:admin", name, "") {
					return git.ErrNotAuthed
				}
			}
			created, err := be.CreateRepository(ctx, name, identity, domain.RepoOptions{Private: false})
			if err != nil {
				log.Errorf("failed to create repo: %s", err)
				return err
			}
			scmd.Env = append(scmd.Env, hooks.RepoIDEnv+"="+strconv.FormatInt(created.ID, 10))
			createRepoCounter.WithLabelValues(name).Inc()
		}

		if err := service.Handler(ctx, scmd); err != nil {
			logger.Error("failed to handle git service", "service", service, "err", err, "repo", name)
			defer func() {
				if repo == nil {
					be.DeleteRepository(ctx, name) //nolint: errcheck
				}
			}()

			return git.ErrSystemMalfunction
		}

		if err := git.EnsureDefaultBranch(ctx, scmd.Dir); err != nil {
			logger.Error("failed to ensure default branch", "err", err, "repo", name)
			return git.ErrSystemMalfunction
		}

		receivePackCounter.WithLabelValues(name).Inc()

		return nil
	case git.UploadPackService, git.UploadArchiveService:
		if accessLevel < domain.ReadOnlyAccess {
			return errUnreadable
		}

		if repo == nil {
			return git.ErrInvalidRepo
		}

		switch service {
		case git.UploadArchiveService:
			uploadArchiveCounter.WithLabelValues(name).Inc()
			defer func() {
				uploadArchiveSeconds.WithLabelValues(name).Add(time.Since(start).Seconds())
			}()
		default:
			uploadPackCounter.WithLabelValues(name).Inc()
			defer func() {
				uploadPackSeconds.WithLabelValues(name).Add(time.Since(start).Seconds())
			}()
		}

		err := service.Handler(ctx, scmd)
		if errors.Is(err, git.ErrInvalidRepo) {
			return git.ErrInvalidRepo
		} else if err != nil {
			logger.Error("failed to handle git service", "service", service, "err", err, "repo", name)
			return git.ErrSystemMalfunction
		}

		return nil
	case git.LFSTransferService, git.LFSAuthenticateService:
		if accessLevel < domain.ReadOnlyAccess {
			return errUnreadable
		}
		operation := args[1]
		switch operation {
		case lfs.OperationDownload:
		case lfs.OperationUpload:
			if accessLevel < domain.ReadWriteAccess {
				return git.ErrNotAuthed
			}
		default:
			return git.ErrInvalidRequest
		}

		if repo == nil {
			return git.ErrInvalidRepo
		}

		scmd.Args = []string{
			name,
			args[1],
		}

		switch service {
		case git.LFSTransferService:
			lfsTransferCounter.WithLabelValues(name, operation).Inc()
			defer func() {
				lfsTransferSeconds.WithLabelValues(name, operation).Add(time.Since(start).Seconds())
			}()
		default:
			lfsAuthenticateCounter.WithLabelValues(name, operation).Inc()
			defer func() {
				lfsAuthenticateSeconds.WithLabelValues(name, operation).Add(time.Since(start).Seconds())
			}()
		}

		if err := service.Handler(ctx, scmd); err != nil {
			logger.Error("failed to handle lfs service", "service", service, "err", err, "repo", name)
			if errors.Is(err, domain.ErrUserNotFound) {
				// Only users can get an LFS token.
				return git.ErrNotAuthed
			}
			return git.ErrSystemMalfunction
		}

		return nil
	}

	return errors.New("unsupported git service")
}
