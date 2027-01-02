package git

import (
	"context"
	"fmt"
	"strings"
)

// UpdateServerInfo updates the server info file for the given repo path.
func UpdateServerInfo(ctx context.Context, path string) error {
	if !isGitDir(path) {
		return ErrNotAGitRepository
	}

	if out, err := internalCommand(ctx, path, "update-server-info").CombinedOutput(); err != nil {
		return fmt.Errorf("update-server-info: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
