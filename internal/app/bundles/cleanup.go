package bundles

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Cleanup is what a cleanup removed or, as a dry run, would remove.
type Cleanup struct {
	DryRun bool
	// Keep is how many never promoted builds of each app stay.
	Keep    int
	Removed []RemovedBuild
}

// RemovedBuild is a removed build with the files that nothing else used.
type RemovedBuild struct {
	domain.WebBundleBuild
	files []domain.WebBundleContent
}

// Freed returns the size of the files removed with the build. It is 0 if other
// builds or uploads use all of them.
func (r RemovedBuild) Freed() int64 {
	var n int64
	for _, f := range r.files {
		n += f.Size
	}
	return n
}

// Freed returns the size of all removed files.
func (c *Cleanup) Freed() int64 {
	var n int64
	for _, r := range c.Removed {
		n += r.Freed()
	}
	return n
}

var errDryRun = errors.New("dry run")

// Cleanup removes the builds that nobody needs any more: those never promoted
// on any channel, except the newest ones of each app. Files that another bundle
// or an upload in progress uses stay. A dry run makes the same changes to the
// database and rolls them back, so it lists exactly what would go. by is who
// asked for the cleanup, for the log.
func (s *Service) Cleanup(ctx context.Context, by string, dryRun bool) (*Cleanup, error) {
	keep, err := s.KeepUnpromoted(ctx)
	if err != nil {
		return nil, err
	}
	done := &Cleanup{DryRun: dryRun, Keep: keep}
	err = s.locked(ctx, func(tx domain.Store) error {
		builds, err := tx.ListRemovableWebBundles(ctx, keep)
		if err != nil {
			return err
		}
		for _, b := range builds {
			files, err := tx.DeleteWebBundleOfApp(ctx, b.ProjectID, b.AppID, b.Digest)
			if err != nil {
				return err
			}
			done.Removed = append(done.Removed, RemovedBuild{WebBundleBuild: b, files: files})
		}
		if dryRun {
			return errDryRun
		}
		return nil
	})
	if dryRun && errors.Is(err, errDryRun) {
		return done, nil
	}
	if err != nil {
		return nil, err
	}
	// Log all of them first: they are gone from the database whatever happens to
	// the files.
	for _, r := range done.Removed {
		s.logger.Info("removed an old web bundle", "project", r.ProjectID, "app", r.AppID, "digest", r.Digest,
			"uploaded_at", r.UploadedAt, "files", len(r.files), "freed_bytes", r.Freed(), "principal", by)
	}
	for _, r := range done.Removed {
		if len(r.files) > 0 {
			s.removeUnrecorded(ctx, r.ProjectID, r.files)
		}
	}
	return done, nil
}

// KeepUnpromoted returns how many never promoted builds of each app the cleanup
// keeps. Unlike other settings, an unusable value
// is an error: the default might remove builds that the administrator meant to
// keep.
func (s *Service) KeepUnpromoted(ctx context.Context) (int, error) {
	set, err := s.settings.Get(ctx, domain.SettingWebBundleKeepUnpromoted)
	if err != nil {
		return 0, err
	}
	if set.Invalid != nil {
		return 0, fmt.Errorf("setting %s: %w", set.Key, set.Invalid)
	}
	return strconv.Atoi(set.Value)
}
