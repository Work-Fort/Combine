package domain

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
	"path"
)

// LFSStorages is the port for the content of LFS objects.
type LFSStorages interface {
	// Repo returns the files of the repository with this ID.
	Repo(repoID int64) LFSStorage
}

// LFSStorage has the files of one repository. Objects are below "objects", see
// LFSPointer.RelativePath. A name that would leave the storage is refused.
type LFSStorage interface {
	// Open and Delete return fs.ErrNotExist if there is no such file.
	Open(name string) (LFSFile, error)
	Delete(name string) error
	Stat(name string) (fs.FileInfo, error)
	Exists(name string) (bool, error)
	// IsSameFile reports whether name still is the file that info describes, and
	// not gone or replaced.
	IsSameFile(name string, info fs.FileInfo) (bool, error)
	// Put writes a file and returns how many bytes it got.
	Put(name string, r io.Reader) (int64, error)
	// List returns the names of all files below dir. It is empty if dir does not exist.
	List(dir string) ([]string, error)
	Rename(oldName, newName string) error
}

// LFSFile is an open file of an LFSStorage.
type LFSFile interface {
	io.Seeker
	fs.File
	Name() string
}

// LFSClient is the port for getting LFS objects from another server.
type LFSClient interface {
	// Download calls fn for each object, with its content or why there is none.
	Download(ctx context.Context, objects []LFSPointer, fn LFSDownload) error
}

// LFSDownload gets the content of an object. It closes content.
type LFSDownload func(p LFSPointer, content io.ReadCloser, objectError error) error

// ErrLFSContentMismatch means that content does not have the object ID or size that
// its pointer names.
var ErrLFSContentMismatch = errors.New("content does not match the object")

// StoreLFSObject stores content as the object p of a repository and records it.
// The content goes to a temporary file first. Unless it has the hash and size of
// p, StoreLFSObject returns ErrLFSContentMismatch, and neither records nor keeps it.
func StoreLFSObject(ctx context.Context, store Store, strg LFSStorage, repoID int64, p LFSPointer, content io.Reader) error {
	if !p.IsValid() {
		return fmt.Errorf("%w: invalid object ID or size", ErrLFSContentMismatch)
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
		return fmt.Errorf("%w: cut off after %d of %d bytes", ErrLFSContentMismatch, size, p.Size)
	}
	if err != nil {
		return err
	}
	if size != p.Size {
		return fmt.Errorf("%w: size is not %d", ErrLFSContentMismatch, p.Size)
	}
	if oid := hex.EncodeToString(hash.Sum(nil)); oid != p.Oid {
		return fmt.Errorf("%w: SHA-256 is %s, not %s", ErrLFSContentMismatch, oid, p.Oid)
	}

	object := path.Join("objects", p.RelativePath())
	err = store.Transaction(ctx, func(tx Store) error {
		if err := tx.CreateLFSObject(ctx, repoID, p.Oid, p.Size); err != nil {
			return err
		}
		return strg.Rename(temp, object)
	})
	if errors.Is(err, ErrAlreadyExists) {
		// Another upload of the same object was faster.
		return strg.Rename(temp, object)
	}
	return err
}

// RecordStoredLFSObject records the file that is stored as the object oid, but that
// the database does not know. It reads the whole file and records its real size.
// A file with another hash is moved aside. It returns false if there is no good
// file, so that the object counts as missing.
func RecordStoredLFSObject(ctx context.Context, store Store, strg LFSStorage, repoID int64, oid string) (LFSPointer, bool, error) {
	name := path.Join("objects", LFSPointer{Oid: oid}.RelativePath())
	found, info, err := HashLFSObject(strg, name)
	if errors.Is(err, fs.ErrNotExist) {
		return LFSPointer{}, false, nil
	}
	if err != nil {
		return LFSPointer{}, false, err
	}
	if found.Oid != oid {
		_, err := MoveLFSObjectAside(strg, name, info)
		return LFSPointer{}, false, err
	}
	err = store.CreateLFSObject(ctx, repoID, oid, found.Size)
	if err != nil && !errors.Is(err, ErrAlreadyExists) {
		return LFSPointer{}, false, err
	}
	return found, true, nil
}

// HashLFSObject reads a stored file and returns the object ID and size that its
// content has. The file info identifies the file that was read.
func HashLFSObject(strg LFSStorage, name string) (LFSPointer, fs.FileInfo, error) {
	f, err := strg.Open(name)
	if err != nil {
		return LFSPointer{}, nil, err
	}
	defer f.Close() //nolint: errcheck
	info, err := f.Stat()
	if err != nil {
		return LFSPointer{}, nil, err
	}
	p, err := GenerateLFSPointer(f)
	return p, info, err
}

// MoveLFSObjectAside moves a bad file from the objects to the directory "corrupt" and
// returns its new name. It leaves the file alone and returns "" if it is gone or
// is no longer the one that info describes, because an upload replaced it.
func MoveLFSObjectAside(strg LFSStorage, name string, info fs.FileInfo) (string, error) {
	if same, err := strg.IsSameFile(name, info); err != nil || !same {
		return "", err
	}
	aside := path.Join("corrupt", path.Base(name)+"-"+rand.Text())
	err := strg.Rename(name, aside)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return aside, err
}
