package githook

import (
	"context"
	"io"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
)

// enforcePreReceivePolicy is checkPreReceivePolicy without the first push.
func enforcePreReceivePolicy(ctx context.Context, cfg *config.Config, repoName string, opts []domain.HookArg, stderr io.Writer) error {
	first, err := checkPreReceivePolicy(config.WithContext(ctx, cfg), repoName, opts, stderr)
	if err == nil && first {
		return domain.ErrFirstPush
	}
	return err
}
