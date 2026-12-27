package bundles

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
)

// The promoted folder holds what a backup needs besides the database: the file
// index and the files of each build that is live on a channel or was before the
// live one.

// wakeBackup makes Run update the promoted folder soon. It never blocks.
func (s *Service) wakeBackup() {
	select {
	case s.promoted <- struct{}{}:
	default: // an update that will see the change is due already
	}
}

// updateBackup is syncPromoted for Run. It reports whether it succeeded.
func (s *Service) updateBackup(ctx context.Context) bool {
	err := s.syncPromoted(ctx)
	if err != nil && ctx.Err() == nil {
		s.logger.Error("failed to update the backup folder of promoted web bundles", "dir", s.files.PromotedDir(), "err", err)
	}
	return err == nil
}

// syncPromoted makes the promoted folder match the database. Files that the
// bundles folder lost come back from the promoted folder, which is how a backup
// is restored. Only Run calls it, so no two calls overlap. Nothing is synced to
// disk: the next start repairs what a crash loses.
func (s *Service) syncPromoted(ctx context.Context) error {
	builds, err := s.store.ListPromotedWebBundles(ctx)
	if err != nil {
		return err
	}
	if len(builds) == 0 {
		// Channels never become empty again. If the folder has files, then the
		// database is not restored yet, so leave them alone.
		return nil
	}
	files, manifests := make(map[domain.WebBundleFileKey]bool), make(map[domain.WebBundleFileKey]bool)
	var errs []error
	for _, b := range builds {
		var m combinev1.WebBundleManifest
		if err := wire.Unmarshal([]byte(b.Manifest), &m); err != nil {
			// Without its list of files, nothing is safe to remove.
			return fmt.Errorf("decode the stored manifest of %s: %w", b.Digest, err)
		}
		for _, f := range m.GetFiles() {
			key := domain.WebBundleFileKey{ProjectID: b.ProjectID, Hash: f.GetSha256()}
			if files[key] {
				continue
			}
			files[key] = true
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.linkPromoted(ctx, b.ProjectID, domain.WebBundleContent{SHA256: f.GetSha256(), Size: f.GetSize()}); err != nil {
				errs = append(errs, fmt.Errorf("file %s of %s: %w", f.GetSha256(), b.ProjectID, err))
			}
		}
		manifests[domain.WebBundleFileKey{ProjectID: b.ProjectID, Hash: b.Digest}] = true
		if err := s.files.PromoteManifest(b.ProjectID, b.Digest, b.Manifest); err != nil {
			errs = append(errs, err)
		}
	}
	// Last, so that the folder has the live builds at all times.
	return errors.Join(append(errs, s.files.PrunePromoted(files, manifests))...)
}

// linkPromoted makes both folders have the same good file.
func (s *Service) linkPromoted(ctx context.Context, projectID string, c domain.WebBundleContent) error {
	ok, err := s.onDisk(projectID, c)
	if err != nil {
		return err
	}
	if ok {
		return s.files.Promote(projectID, c.SHA256)
	}
	if err := s.verifyPromoted(projectID, c.SHA256); err != nil {
		return fmt.Errorf("missing or damaged, and not in the backup folder either: %w", err)
	}
	if err := s.locked(ctx, func(tx domain.Store) error {
		if err := tx.CreateWebBundleObject(ctx, projectID, c.SHA256, c.Size, s.now()); err != nil {
			return err
		}
		return s.files.Restore(projectID, c.SHA256)
	}); err != nil {
		return err
	}
	s.logger.Warn("restored a web bundle file from the backup folder", "project", projectID, "sha256", c.SHA256)
	return nil
}

func (s *Service) verifyPromoted(projectID, sha string) error {
	f, err := s.files.OpenPromoted(projectID, sha)
	if err != nil {
		return err
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != sha {
		return fmt.Errorf("%s has the SHA-256 %s", f.Name(), got)
	}
	return nil
}
