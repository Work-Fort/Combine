package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Server is the domain.GitServer that runs Git's own commands.
type Server struct {
	Repos *Repositories
	// LogDir gets the log of the hooks.
	LogDir string
	// Env returns the settings that hooks get.
	Env func() []string
}

var _ domain.GitServer = Server{}

// Serve implements domain.GitServer.
func (s Server) Serve(ctx context.Context, service domain.GitService, repo string, call domain.GitCall) error {
	switch service {
	case domain.GitUploadPack, domain.GitUploadArchive, domain.GitReceivePack:
	default:
		return fmt.Errorf("unsupported service: %s", service)
	}
	dir := s.Repos.Path(repo)
	var env []string
	if s.Env != nil {
		env = s.Env()
	}
	call.Env = append(append(env,
		"COMBINE_REPO_PATH="+dir,
		"COMBINE_LOG_PATH="+filepath.Join(s.LogDir, "hooks.log"),
	), call.Env...)
	return serve(ctx, service, dir, call)
}

// EnsureDefaultBranch implements domain.GitServer.
func (s Server) EnsureDefaultBranch(ctx context.Context, repo string) error {
	return EnsureDefaultBranch(ctx, s.Repos.Path(repo))
}

// UpdateServerInfo implements domain.GitServer.
func (s Server) UpdateServerInfo(ctx context.Context, repo string) error {
	return UpdateServerInfo(ctx, s.Repos.Path(repo))
}

// Files implements domain.GitServer. Links that lead out of the repository are refused.
func (s Server) Files(repo string) fs.FS { return rootFS(s.Repos.Path(repo)) }

// ServeGitConfigArgs returns per-invocation `-c key=value` flags for Git
// upload-pack, upload-archive, and receive-pack server processes.
func ServeGitConfigArgs() []string {
	return []string{
		// Enable partial clones and SHA-1 want negotiation
		"-c", "uploadpack.allowFilter=true",
		"-c", "uploadpack.allowAnySHA1InWant=true",
		// Enable push options
		"-c", "receive.advertisePushOptions=true",
		// Decouple heavy GC/repack from push/fetch request latency
		"-c", "receive.autogc=false",
		"-c", "gc.auto=0",
		"-c", "maintenance.auto=false",
		// Use precomputed commit-graph, multi-pack-index, and pack bitmaps
		"-c", "core.commitGraph=true",
		"-c", "fetch.writeCommitGraph=false",
		"-c", "core.multiPackIndex=true",
		"-c", "pack.useBitmaps=true",
		"-c", "pack.useBitmapBoundaryTraversal=true",
		// Never "multi": in git 2.47.3, multi-pack reuse can crash pack-objects or send a
		// broken pack on a full clone. This also overrides repositories that
		// still have "multi" in their local config.
		"-c", "pack.allowPackReuse=false",
		// Disable LFS filters on the server
		"-c", "filter.lfs.required=",
		"-c", "filter.lfs.smudge=",
		"-c", "filter.lfs.clean=",
		// Start no program that the repository names
		"-c", "core.fsmonitor=false",
	}
}

// serve runs a service with the git binary.
func serve(ctx context.Context, svc domain.GitService, dir string, scmd domain.GitCall) error {
	cmd := exec.CommandContext(ctx, "git")
	cmd.Dir = dir
	cmd.Args = append(cmd.Args, ServeGitConfigArgs()...)
	if svc != domain.GitReceivePack {
		// Only a push has hooks of Combine.
		cmd.Args = append(cmd.Args, "-c", "core.hooksPath=/dev/null")
	}
	cmd.Args = append(cmd.Args, svc.Name())
	if scmd.StatelessRPC {
		cmd.Args = append(cmd.Args, "--stateless-rpc")
	}
	if scmd.AdvertiseRefs {
		cmd.Args = append(cmd.Args, "--advertise-refs")
	}
	cmd.Args = append(cmd.Args, ".")
	// The hooks get this too. What they know of the server and the caller is only in scmd.Env.
	cmd.Env = append(domain.WithoutHookCallerEnv(baseEnv(tlsEnv...)), scmd.Env...)

	var (
		err    error
		stdin  io.WriteCloser
		stdout io.ReadCloser
		stderr io.ReadCloser
	)

	if scmd.Stdin != nil {
		stdin, err = cmd.StdinPipe()
		if err != nil {
			return err
		}
	}

	if scmd.Stdout != nil {
		stdout, err = cmd.StdoutPipe()
		if err != nil {
			return err
		}
	}

	// Always read stderr, so that a failure can be reported with git's message
	// even when the transport has nowhere to send it (HTTP).
	stderr, err = cmd.StderrPipe()
	if err != nil {
		return err
	}
	var errTail tailBuffer
	errOut := io.Writer(&errTail)
	if scmd.Stderr != nil {
		errOut = io.MultiWriter(&errTail, scmd.Stderr)
	}

	if err := cmd.Start(); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return domain.ErrInvalidRepo
		}
		return err
	}

	wg := &sync.WaitGroup{}

	// stdin
	if scmd.Stdin != nil {
		go func() {
			defer stdin.Close() //nolint: errcheck
			if _, err := io.Copy(stdin, scmd.Stdin); err != nil {
				log.Errorf("git service: failed to copy stdin: %v", err)
			}
		}()
	}

	// stdout
	if scmd.Stdout != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := io.Copy(scmd.Stdout, stdout); err != nil {
				log.Errorf("git service: failed to copy stdout: %v", err)
			}
		}()
	}

	// stderr
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := io.Copy(errOut, stderr); err != nil {
			log.Errorf("git service: failed to copy stderr: %v", err)
		}
	}()

	// Ensure all the output is written before waiting for the command to
	// finish.
	// Stdin is handled by the client side.
	wg.Wait()

	err = cmd.Wait()
	if err != nil && errors.Is(err, os.ErrNotExist) {
		return domain.ErrInvalidRepo
	} else if err != nil {
		if msg := errTail.String(); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}

		return err
	}

	return nil
}

// maxErrTail is how much of git's stderr is kept for error messages.
const maxErrTail = 4096

// tailBuffer is a writer that keeps the last maxErrTail bytes written to it.
type tailBuffer struct {
	buf []byte
}

// Write implements io.Writer.
func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if extra := len(t.buf) - maxErrTail; extra > 0 {
		t.buf = append(t.buf[:0], t.buf[extra:]...)
	}
	return len(p), nil
}

// String returns the kept output without surrounding whitespace.
func (t *tailBuffer) String() string {
	return strings.TrimSpace(string(t.buf))
}
