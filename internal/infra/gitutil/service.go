package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Service is a Git service type.
type Service string

const (
	// UploadPackService is the upload-pack service.
	UploadPackService Service = "git-upload-pack"
	// UploadArchiveService is the upload-archive service.
	UploadArchiveService Service = "git-upload-archive"
	// ReceivePackService is the receive-pack service.
	ReceivePackService Service = "git-receive-pack"
	// LFSTransferService is the LFS transfer service.
	LFSTransferService Service = "git-lfs-transfer"
	// LFSAuthenticateService is the LFS authenticate service.
	LFSAuthenticateService = "git-lfs-authenticate"
)

// String returns the string representation of the service.
func (s Service) String() string {
	return string(s)
}

// Name returns the name of the service.
func (s Service) Name() string {
	return strings.TrimPrefix(s.String(), "git-")
}

// Handler is the service handler.
func (s Service) Handler(ctx context.Context, cmd ServiceCommand) error {
	switch s {
	case UploadPackService, UploadArchiveService, ReceivePackService:
		return gitServiceHandler(ctx, s, cmd)
	case LFSTransferService:
		return LFSTransfer(ctx, cmd)
	case LFSAuthenticateService:
		return LFSAuthenticate(ctx, cmd)
	default:
		return fmt.Errorf("unsupported service: %s", s)
	}
}

// ServiceHandler is a git service command handler.
type ServiceHandler func(ctx context.Context, cmd ServiceCommand) error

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
	}
}

// gitServiceHandler is the default service handler using the git binary.
func gitServiceHandler(ctx context.Context, svc Service, scmd ServiceCommand) error {
	cmd := exec.CommandContext(ctx, "git")
	cmd.Dir = scmd.Dir
	cmd.Args = append(cmd.Args, ServeGitConfigArgs()...)
	cmd.Args = append(cmd.Args, svc.Name())
	if len(scmd.Args) > 0 {
		cmd.Args = append(cmd.Args, scmd.Args...)
	}

	cmd.Args = append(cmd.Args, ".")

	cmd.Env = domain.WithoutHookCallerEnv(os.Environ())
	if len(scmd.Env) > 0 {
		cmd.Env = append(cmd.Env, scmd.Env...)
	}

	if scmd.CmdFunc != nil {
		scmd.CmdFunc(cmd)
	}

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
			return ErrInvalidRepo
		}
		return err
	}

	wg := &sync.WaitGroup{}

	// stdin
	if scmd.Stdin != nil {
		go func() {
			defer stdin.Close() //nolint: errcheck
			if _, err := io.Copy(stdin, scmd.Stdin); err != nil {
				log.Errorf("gitServiceHandler: failed to copy stdin: %v", err)
			}
		}()
	}

	// stdout
	if scmd.Stdout != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := io.Copy(scmd.Stdout, stdout); err != nil {
				log.Errorf("gitServiceHandler: failed to copy stdout: %v", err)
			}
		}()
	}

	// stderr
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := io.Copy(errOut, stderr); err != nil {
			log.Errorf("gitServiceHandler: failed to copy stderr: %v", err)
		}
	}()

	// Ensure all the output is written before waiting for the command to
	// finish.
	// Stdin is handled by the client side.
	wg.Wait()

	err = cmd.Wait()
	if err != nil && errors.Is(err, os.ErrNotExist) {
		return ErrInvalidRepo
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

// ServiceCommand is used to run a git service command.
type ServiceCommand struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Dir    string
	Env    []string
	Args   []string

	// Modifier functions
	CmdFunc func(*exec.Cmd)
}

// UploadPack runs the git upload-pack protocol against the provided repo.
func UploadPack(ctx context.Context, cmd ServiceCommand) error {
	return gitServiceHandler(ctx, UploadPackService, cmd)
}

// UploadArchive runs the git upload-archive protocol against the provided repo.
func UploadArchive(ctx context.Context, cmd ServiceCommand) error {
	return gitServiceHandler(ctx, UploadArchiveService, cmd)
}

// ReceivePack runs the git receive-pack protocol against the provided repo.
func ReceivePack(ctx context.Context, cmd ServiceCommand) error {
	return gitServiceHandler(ctx, ReceivePackService, cmd)
}
