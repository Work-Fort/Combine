package hook

import (
	"context"
	"io"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
)

// enforcePreReceivePolicy is checkPreReceivePolicy without the first push.
func enforcePreReceivePolicy(ctx context.Context, cfg *config.Config, repoName string, opts []hooks.HookArg, stderr io.Writer) error {
	first, err := checkPreReceivePolicy(ctx, cfg, repoName, opts, stderr)
	if err == nil && first {
		return domain.ErrFirstPush
	}
	return err
}

