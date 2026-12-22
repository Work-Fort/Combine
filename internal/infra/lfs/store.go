package lfs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/storage"
)

// ErrContentMismatch means that content does not have the object ID or size that
// its pointer names.
var ErrContentMismatch = errors.New("content does not match the object")

// StoreObject stores content as the object p of a repository and records it.
// The content goes to a temporary file first. Unless it has the hash and size of
// p, StoreObject returns ErrContentMismatch, and neither records nor keeps it.
func StoreObject(ctx context.Context, store domain.Store, strg storage.Storage, repoID int64, p Pointer, content io.Reader) error {
	if !p.IsValid() {
		return fmt.Errorf("%w: invalid object ID or size", ErrContentMismatch)
	}

	temp := path.Join("incomplete", p.Oid+rand.Text())
	defer strg.Delete(temp) //nolint: errcheck // gone once it is moved

	// One byte more than announced is enough to see that there is too much.
	limit := p.Size
	if limit < math.MaxInt64 {
		limit++
	}
	hash := sha256.New()
	size, err := strg.Put(temp, io.TeeReader(io.LimitReader(content, limit), hash))
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: cut off after %d of %d bytes", ErrContentMismatch, size, p.Size)
	}
	if err != nil {
		return err
	}
	if size != p.Size {
		return fmt.Errorf("%w: size is not %d", ErrContentMismatch, p.Size)
	}
	if oid := hex.EncodeToString(hash.Sum(nil)); oid != p.Oid {
		return fmt.Errorf("%w: SHA-256 is %s, not %s", ErrContentMismatch, oid, p.Oid)
	}

	object := path.Join("objects", p.RelativePath())
	err = store.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.CreateLFSObject(ctx, repoID, p.Oid, p.Size); err != nil {
			return err
		}
		return strg.Rename(temp, object)
	})
	if errors.Is(err, domain.ErrAlreadyExists) {
		// Another upload of the same object was faster.
		return strg.Rename(temp, object)
	}
	return err
}

// RecordStoredObject records the file that is stored as the object oid, but that
// the database does not know. It reads the whole file and records its real size.
// A file with another hash is moved aside. It returns false if there is no good
// file, so that the object counts as missing.
func RecordStoredObject(ctx context.Context, store domain.Store, strg storage.Storage, repoID int64, oid string) (Pointer, bool, error) {
	name := path.Join("objects", Pointer{Oid: oid}.RelativePath())
	found, info, err := HashObject(strg, name)
	if errors.Is(err, fs.ErrNotExist) {
		return Pointer{}, false, nil
	}
	if err != nil {
		return Pointer{}, false, err
	}
	if found.Oid != oid {
		_, err := MoveAside(strg, name, info)
		return Pointer{}, false, err
	}
	err = store.CreateLFSObject(ctx, repoID, oid, found.Size)
	if err != nil && !errors.Is(err, domain.ErrAlreadyExists) {
		return Pointer{}, false, err
	}
	return found, true, nil
}

// HashObject reads a stored file and returns the object ID and size that its
// content has. The file info identifies the file that was read.
func HashObject(strg storage.Storage, name string) (Pointer, fs.FileInfo, error) {
	f, err := strg.Open(name)
	if err != nil {
		return Pointer{}, nil, err
	}
	defer f.Close() //nolint: errcheck
	info, err := f.Stat()
	if err != nil {
		return Pointer{}, nil, err
	}
	p, err := GeneratePointer(f)
	return p, info, err
}

// MoveAside moves a bad file from the objects to the directory "corrupt" and
// returns its new name. It leaves the file alone and returns "" if it is gone or
// is no longer the one that info describes, because an upload replaced it.
func MoveAside(strg storage.Storage, name string, info fs.FileInfo) (string, error) {
	now, err := strg.Stat(name)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !os.SameFile(now, info) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	aside := path.Join("corrupt", path.Base(name)+"-"+rand.Text())
	err = strg.Rename(name, aside)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return aside, err
}
