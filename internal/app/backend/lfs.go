package backend

import (
	"context"
	"errors"
	"io"
	"path"

	"github.com/Work-Fort/Combine/internal/domain"
)

// StoreRepoMissingLFSObjects stores missing LFS objects for a repository.
func (d *Backend) StoreRepoMissingLFSObjects(ctx context.Context, repoName string, client domain.LFSClient) error {
	repo, err := d.store.GetRepoByName(ctx, repoName)
	if err != nil {
		return err
	}

	// TODO: support S3 storage
	strg := d.cfg.Ports.LFS.Repo(repo.ID)
	r, err := d.OpenRepo(repoName)
	if err != nil {
		return err
	}

	download := func(pointers []domain.LFSPointer) error {
		return client.Download(ctx, pointers, func(p domain.LFSPointer, content io.ReadCloser, objectError error) error {
			if objectError != nil {
				return objectError
			}

			defer content.Close() //nolint: errcheck
			return domain.StoreLFSObject(ctx, d.store, strg, repo.ID, p, content)
		})
	}

	var batch []domain.LFSPointer
	if err := r.EachLFSPointer(ctx, func(pointer domain.LFSPointer) error {
		obj, err := d.store.GetLFSObjectByOid(ctx, repo.ID, pointer.Oid)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return err
		}

		exist, err := strg.Exists(path.Join("objects", pointer.RelativePath()))
		if err != nil {
			return err
		}

		if exist && (obj == nil || obj.ID == 0) {
			_, exist, err = domain.RecordStoredLFSObject(ctx, d.store, strg, repo.ID, pointer.Oid)
			if err != nil {
				return err
			}
		}
		if !exist {
			batch = append(batch, pointer)
			// Limit batch requests to 20 objects
			if len(batch) >= 20 {
				if err := download(batch); err != nil {
					return err
				}

				batch = nil
			}
		}
		return nil
	}); err != nil {
		return err
	}

	if len(batch) > 0 {
		return download(batch)
	}
	return nil
}
