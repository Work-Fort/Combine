package git

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// Maintain performs non-blocking incremental Git housekeeping on a bare
// repository: correction of stored pack reuse config, commit-graph chains,
// loose-objects, ref compaction (including reftables), geometric
// incremental-repack, and multi-pack-index + reachability bitmaps whenever
// packfiles and refs exist.
func (r *Repository) Maintain(ctx context.Context) error {
	if err := DisableMultiPackReuse(ctx, r.Path); err != nil {
		return err
	}

	// Skip --task=incremental-repack when no packfiles exist yet, since Git's
	// multi-pack-index inside incremental-repack errors on empty pack dirs.
	maintCmd := internalCommand(ctx, r.Path,
		"-c", "maintenance.auto=false",
		"maintenance", "run",
		"--task=commit-graph",
		"--task=loose-objects",
		"--task=pack-refs",
	)
	if out, err := maintCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git maintenance run: %w: %s", err, strings.TrimSpace(string(out)))
	}

	packs, err := filepath.Glob(filepath.Join(r.Path, "objects", "pack", "*.pack"))
	if err != nil {
		return fmt.Errorf("glob packfiles: %w", err)
	}
	if len(packs) == 0 {
		return nil
	}

	repackCmd := internalCommand(ctx, r.Path,
		"-c", "maintenance.auto=false",
		"maintenance", "run",
		"--task=incremental-repack",
	)
	if out, err := repackCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git maintenance incremental-repack: %w: %s", err, strings.TrimSpace(string(out)))
	}

	refsCmd := internalCommand(ctx, r.Path, "show-ref")
	refsOut, _ := refsCmd.CombinedOutput()
	if strings.TrimSpace(string(refsOut)) == "" {
		return nil
	}

	midxCmd := internalCommand(ctx, r.Path,
		"-c", "pack.writeBitmapHashCache=true",
		"-c", "pack.writeBitmapLookupTable=true",
		"multi-pack-index", "write", "--bitmap",
	)
	if out, err := midxCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git multi-pack-index write --bitmap: %w: %s", err, strings.TrimSpace(string(out)))
	}

	return nil
}
