package backend

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
	"github.com/Work-Fort/Combine/internal/infra/storage"
)

// LFSProblem is something wrong with a stored LFS object.
type LFSProblem struct {
	// Name is the object ID, or the file name if that is not an object's.
	Name     string
	Problem  string
	Repaired bool
	// Repair says what was done, or why it failed.
	Repair string
}

// VerifyLFSObjects reads every stored LFS object of a repository and compares it
// with its name and its recorded size. It calls report for each problem and
// returns the number of objects it looked at.
//
// With repair, it moves bad files aside and deletes their rows, so that the next
// push uploads them again. It also deletes rows without a file, and corrects the
// recorded size of a file whose content is right.
func (d *Backend) VerifyLFSObjects(ctx context.Context, repoName string, repair bool, report func(LFSProblem)) (int, error) {
	repo, err := d.store.GetRepoByName(ctx, repoName)
	if err != nil {
		return 0, err
	}
	strg := storage.NewLocalStorage(filepath.Join(d.cfg.DataDir, "lfs", strconv.FormatInt(repo.ID, 10)))

	// Rows come first: the file of a row that is already there must exist.
	objs, err := d.store.ListLFSObjects(ctx, repo.ID)
	if err != nil {
		return 0, err
	}
	names, err := strg.List("objects")
	if err != nil {
		return 0, err
	}
	rows := make(map[string]*domain.LFSObject, len(objs))
	for _, obj := range objs {
		name := path.Join("objects", lfs.Pointer{Oid: obj.Oid}.RelativePath())
		rows[name] = obj
	}
	onDisk := make(map[string]bool, len(names))
	for _, name := range names {
		onDisk[name] = true
	}
	for name := range rows {
		if !onDisk[name] {
			names = append(names, name)
		}
	}

	for i, name := range names {
		if err := ctx.Err(); err != nil {
			return i, err
		}
		p := LFSProblem{Name: path.Base(name)}
		fix := func() (string, error) { return "", errors.New("left as it is") }

		found, info, err := lfs.HashObject(strg, name)
		row := rows[name]
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if row == nil {
				continue // deleted in the meantime
			}
			p.Problem = "file is missing"
			fix = func() (string, error) {
				return "deleted its row", d.store.DeleteLFSObjectByOid(ctx, repo.ID, row.Oid)
			}
		case err != nil:
			// The content may be fine, so repair does not touch it.
			p.Problem = fmt.Sprintf("cannot read file: %v", err)
		case name != path.Join("objects", found.RelativePath()):
			p.Problem = fmt.Sprintf("SHA-256 is %s", found.Oid)
			if found.Oid == p.Name {
				p.Problem = "file is in the wrong directory"
			}
			fix = func() (string, error) { return d.removeBadLFSObject(ctx, strg, repo.ID, name, info) }
		case row != nil && row.Size != found.Size:
			p.Problem = fmt.Sprintf("size is %d, but %d is recorded", found.Size, row.Size)
			fix = func() (string, error) {
				return "corrected the recorded size", d.store.Transaction(ctx, func(tx domain.Store) error {
					if err := tx.DeleteLFSObjectByOid(ctx, repo.ID, row.Oid); err != nil {
						return err
					}
					return tx.CreateLFSObject(ctx, repo.ID, row.Oid, found.Size)
				})
			}
		default:
			continue
		}

		if repair {
			p.Repair, err = fix()
			p.Repaired = err == nil
			if err != nil {
				p.Repair = err.Error()
			}
		}
		report(p)
	}
	return len(names), nil
}

// removeBadLFSObject moves a bad file aside and deletes its row.
func (d *Backend) removeBadLFSObject(ctx context.Context, strg storage.Storage, repoID int64, name string, info fs.FileInfo) (string, error) {
	var aside string
	err := d.store.Transaction(ctx, func(tx domain.Store) error {
		// A misplaced file is not the one that the row of its ID stands for.
		if oid := path.Base(name); name == path.Join("objects", lfs.Pointer{Oid: oid}.RelativePath()) {
			if err := tx.DeleteLFSObjectByOid(ctx, repoID, oid); err != nil {
				return err
			}
		}
		var err error
		aside, err = lfs.MoveAside(strg, name, info)
		if err == nil && aside == "" {
			err = errors.New("the file changed in the meantime, check again")
		}
		return err
	})
	return "moved to " + aside, err
}
