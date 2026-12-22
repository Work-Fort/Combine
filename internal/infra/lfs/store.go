package lfs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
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
