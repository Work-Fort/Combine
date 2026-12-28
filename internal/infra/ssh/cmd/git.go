package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/spf13/cobra"
	gossh "golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/domain/lfs"
	"github.com/Work-Fort/Combine/internal/infra/accesslog"
	"github.com/Work-Fort/Combine/internal/pure/sanitize"
	"github.com/Work-Fort/Combine/internal/pure/sshkey"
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
	} else if pk := PublicKeyFromContext(ctx); pk != nil {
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
	switch domain.GitService(command) {
	case domain.GitUploadPack:
		e.Operation = accesslog.Fetch
	case domain.GitReceivePack:
		e.Operation = accesslog.Push
	case domain.GitUploadArchive:
		e.Operation = accesslog.Archive
	case domain.LFSAuthenticate:
		switch direction {
		case lfs.OperationDownload:
			e.Operation = accesslog.AuthenticateDownload
		case lfs.OperationUpload:
			e.Operation = accesslog.AuthenticateUpload
		default:
			e.Operation = accesslog.Authenticate
		}
	case domain.LFSTransfer:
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
		e.Repo = sanitize.Repo(args[0])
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
	if err != nil && !errors.Is(err, ErrNotAuthed) && !errors.Is(err, domain.ErrInvalidRepo) && !errors.Is(err, ErrInvalidRequest) {
		entry.Fail()
	}
	return err
}

func gitRunE(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	be := backend.FromContext(ctx)
	logger := log.FromContext(ctx)
	start := time.Now()

	// repo should be in the form of "repo.git"
	name := sanitize.Repo(args[0])
	pk := sshkey.From(PublicKeyFromContext(ctx))
	ak := string(pk)
	identity := domain.IdentityFromContext(ctx)
	// Check access level: when policy-file is active, evaluate HuJSON policy;
	// otherwise use identity/public-key DB + admin key checks.
	var accessLevel domain.AccessLevel
	// One snapshot for the whole command.
	pol := policy.ActiveFromContext(ctx)
	authID, hasAuth := domain.CallerFromContext(ctx)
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
		if pk != "" {
			if pkAccess := be.AccessLevelByPublicKey(ctx, name, pk); pkAccess > accessLevel {
				accessLevel = pkAccess
			}
		}
	} else if pk != "" {
		accessLevel = be.AccessLevelByPublicKey(ctx, name, pk)
	} else {
		accessLevel = be.AccessLevelForIdentity(ctx, name, nil)
	}
	// SanitizeRepo keeps names below the repositories; this makes sure.
	if !filepath.IsLocal(name + ".git") {
		return domain.ErrInvalidRepo
	}

	// Set repo in context
	repo, _ := be.Repository(ctx, name)
	ctx = domain.WithRepoContext(ctx, repo)

	// Besides what every Git service gets.
	envs := []string{"COMBINE_PUBLIC_KEY=" + ak}

	// Add GIT_PROTOCOL from session.
	if sess := SessionFromContext(ctx); sess != nil {
		for _, env := range sess.Environ() {
			if strings.HasPrefix(env, "GIT_PROTOCOL=") {
				envs = append(envs, env)
				break
			}
		}
	}

	service := domain.GitService(cmd.Name())
	call := domain.GitCall{
		Stdin:  cmd.InOrStdin(),
		Stdout: cmd.OutOrStdout(),
		Stderr: cmd.ErrOrStderr(),
		Env:    envs,
	}

	// Without a policy, a missing repository gets this answer too, so that private
	// names don't show. A policy already refuses both the same way.
	errUnreadable := domain.ErrInvalidRepo
	if pol != nil {
		errUnreadable = ErrNotAuthed
	}

	switch service {
	case domain.GitReceivePack:
		receivePackCounter.WithLabelValues(name).Inc()
		defer func() {
			receivePackSeconds.WithLabelValues(name).Add(time.Since(start).Seconds())
		}()
		if accessLevel < domain.ReadWriteAccess {
			return ErrNotAuthed
		}
		if repo == nil {
			if pol != nil {
				if !hasAuth || !pol.Allows(policy.CallerOf(authID), "repo:admin", name, "") {
					return ErrNotAuthed
				}
			}
			created, err := be.CreateRepository(ctx, name, identity, domain.RepoOptions{Private: false})
			if err != nil {
				log.Errorf("failed to create repo: %s", err)
				return err
			}
			ctx = domain.WithRepoContext(ctx, created)
			createRepoCounter.WithLabelValues(name).Inc()
		}

		if err := be.ServeGit(ctx, service, name, call); err != nil {
			logger.Error("failed to handle git service", "service", service, "err", err, "repo", name)
			defer func() {
				if repo == nil {
					be.DeleteRepository(ctx, name) //nolint: errcheck
				}
			}()

			return ErrSystemMalfunction
		}

		if err := be.EnsureDefaultBranch(ctx, name); err != nil {
			logger.Error("failed to ensure default branch", "err", err, "repo", name)
			return ErrSystemMalfunction
		}

		receivePackCounter.WithLabelValues(name).Inc()

		return nil
	case domain.GitUploadPack, domain.GitUploadArchive:
		if accessLevel < domain.ReadOnlyAccess {
			return errUnreadable
		}

		if repo == nil {
			return domain.ErrInvalidRepo
		}

		switch service {
		case domain.GitUploadArchive:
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

		err := be.ServeGit(ctx, service, name, call)
		if errors.Is(err, domain.ErrInvalidRepo) {
			return domain.ErrInvalidRepo
		} else if err != nil {
			logger.Error("failed to handle git service", "service", service, "err", err, "repo", name)
			return ErrSystemMalfunction
		}

		return nil
	case domain.LFSTransfer, domain.LFSAuthenticate:
		if accessLevel < domain.ReadOnlyAccess {
			return errUnreadable
		}
		operation := args[1]
		switch operation {
		case lfs.OperationDownload:
		case lfs.OperationUpload:
			if accessLevel < domain.ReadWriteAccess {
				return ErrNotAuthed
			}
		default:
			return ErrInvalidRequest
		}

		if repo == nil {
			return domain.ErrInvalidRepo
		}

		switch service {
		case domain.LFSTransfer:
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

		var err error
		if service == domain.LFSTransfer {
			err = LFSTransfer(ctx, call.Stdin, call.Stdout, operation)
		} else {
			err = lfsAuthenticate(ctx, call.Stdout)
		}
		if err != nil {
			logger.Error("failed to handle lfs service", "service", service, "err", err, "repo", name)
			if errors.Is(err, domain.ErrUserNotFound) {
				// Only users can get an LFS token.
				return ErrNotAuthed
			}
			return ErrSystemMalfunction
		}

		return nil
	}

	return errors.New("unsupported git service")
}

// lfsAuthenticate answers with a token for LFS over HTTP.
func lfsAuthenticate(ctx context.Context, stdout io.Writer) error {
	resp, err := backend.FromContext(ctx).NewLFSToken(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(resp)
}
