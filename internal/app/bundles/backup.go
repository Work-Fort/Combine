package bundles

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
)

// The promoted folder holds what a backup needs besides the database: the file
// index and the files of each build that is live on a channel or was before the
// live one. The files are hard links, so the folder must be on the same volume.
// Its objects are laid out like those of the bundles folder.

// PromotedDir returns the folder to back up.
func (s *Service) PromotedDir() string { return s.dir + "-promoted" }

func (s *Service) promotedObjectPath(projectID, sha string) string {
	return filepath.Join(s.PromotedDir(), "objects", projectID, sha[:2], sha)
}

func (s *Service) promotedIndexPath(projectID, digest string) string {
	return filepath.Join(s.PromotedDir(), "index", projectID, digest+".json")
}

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
		s.logger.Error("failed to update the backup folder of promoted web bundles", "dir", s.PromotedDir(), "err", err)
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
	keep := make(map[string]bool)
	var errs []error
	for _, b := range builds {
		var m combinev1.WebBundleManifest
		if err := wire.Unmarshal([]byte(b.Manifest), &m); err != nil {
			// Without its list of files, nothing is safe to remove.
			return fmt.Errorf("decode the stored manifest of %s: %w", b.Digest, err)
		}
		for _, f := range m.GetFiles() {
			path := s.promotedObjectPath(b.ProjectID, f.GetSha256())
			if keep[path] {
				continue
			}
			keep[path] = true
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.linkPromoted(ctx, b.ProjectID, domain.WebBundleContent{SHA256: f.GetSha256(), Size: f.GetSize()}); err != nil {
				errs = append(errs, fmt.Errorf("file %s of %s: %w", f.GetSha256(), b.ProjectID, err))
			}
		}
		index := s.promotedIndexPath(b.ProjectID, b.Digest)
		keep[index] = true
		if err := writeIfChanged(index, []byte(b.Manifest)); err != nil {
			errs = append(errs, err)
		}
	}
	// Last, so that the folder has the live builds at all times.
	return errors.Join(append(errs, s.prunePromoted(keep))...)
}

// linkPromoted makes both folders have the same good file.
func (s *Service) linkPromoted(ctx context.Context, projectID string, c domain.WebBundleContent) error {
	object, promoted := s.objectPath(projectID, c.SHA256), s.promotedObjectPath(projectID, c.SHA256)
	ok, err := s.onDisk(projectID, c)
	if err != nil {
		return err
	}
	if ok {
		return link(object, promoted)
	}
	if err := verify(promoted, c.SHA256); err != nil {
		return fmt.Errorf("missing or damaged, and not in the backup folder either: %w", err)
	}
	if err := s.locked(ctx, func(tx domain.Store) error {
		if err := tx.CreateWebBundleObject(ctx, projectID, c.SHA256, c.Size, s.now()); err != nil {
			return err
		}
		return link(promoted, object)
	}); err != nil {
		return err
	}
	s.logger.Warn("restored a web bundle file from the backup folder", "project", projectID, "sha256", c.SHA256)
	return nil
}

// link makes newPath a hard link to oldPath, replacing any other file there.
func link(oldPath, newPath string) error {
	if err := os.MkdirAll(filepath.Dir(newPath), 0o750); err != nil {
		return err
	}
	err := os.Link(oldPath, newPath)
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	want, err := os.Stat(oldPath)
	if err != nil {
		return err
	}
	if got, err := os.Lstat(newPath); err == nil && os.SameFile(want, got) {
		return nil
	}
	temp := newPath + ".tmp"
	if err := os.Remove(temp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Link(oldPath, temp); err != nil {
		return err
	}
	return os.Rename(temp, newPath)
}

func verify(path, sha string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != sha {
		return fmt.Errorf("%s has the SHA-256 %s", path, got)
	}
	return nil
}

func writeIfChanged(path string, content []byte) error {
	if got, err := os.ReadFile(path); err == nil && string(got) == string(content) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", content, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// prunePromoted removes every file but those in keep.
func (s *Service) prunePromoted(keep map[string]bool) error {
	return filepath.WalkDir(s.PromotedDir(), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || keep[path] {
			return err
		}
		return os.Remove(path)
	})
}
