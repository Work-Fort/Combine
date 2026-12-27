package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const (
	// LFSHashAlgorithm is the hash algorithm used for Git LFS.
	LFSHashAlgorithm = "sha256"

	// lfsPointerVersion is the string appearing at the first line of LFS pointer files.
	// https://github.com/git-lfs/git-lfs/blob/master/docs/spec.md
	lfsPointerVersion = "version https://git-lfs.github.com/spec/v1"

	// lfsPointerOIDPrefix appears in LFS pointer files on a line before the sha256 hash.
	lfsPointerOIDPrefix = "oid " + LFSHashAlgorithm + ":"
)

var (
	// ErrLFSMissingPrefix occurs if the content lacks the LFS prefix
	ErrLFSMissingPrefix = errors.New("content lacks the LFS prefix")

	// ErrLFSInvalidStructure occurs if the content has an invalid structure
	ErrLFSInvalidStructure = errors.New("content has an invalid structure")

	// ErrLFSInvalidOID occurs if the oid has an invalid format
	ErrLFSInvalidOID = errors.New("OID has an invalid format")
)

// LFSPointer is the ID and size of an LFS object, which a pointer file in Git
// holds in place of its content.
type LFSPointer struct {
	Oid  string `json:"oid"`
	Size int64  `json:"size"`
}

var lfsOIDPattern = regexp.MustCompile(`^[a-f\d]{64}$`)

// ParseLFSPointer will return a pointer if the provided byte slice is a pointer file or an error otherwise.
func ParseLFSPointer(buf []byte) (LFSPointer, error) {
	var p LFSPointer

	headString := string(buf)
	if !strings.HasPrefix(headString, lfsPointerVersion) {
		return p, ErrLFSMissingPrefix
	}

	splitLines := strings.Split(headString, "\n")
	if len(splitLines) < 3 {
		return p, ErrLFSInvalidStructure
	}

	oid := strings.TrimPrefix(splitLines[1], lfsPointerOIDPrefix)
	if len(oid) != 64 || !lfsOIDPattern.MatchString(oid) {
		return p, ErrLFSInvalidOID
	}
	size, err := strconv.ParseInt(strings.TrimPrefix(splitLines[2], "size "), 10, 64)
	if err != nil {
		return p, err
	}

	p.Oid = oid
	p.Size = size

	return p, nil
}

// IsValid checks if the pointer has a valid structure.
// It doesn't check if the pointed-to-content exists.
func (p LFSPointer) IsValid() bool {
	if len(p.Oid) != 64 {
		return false
	}
	if !lfsOIDPattern.MatchString(p.Oid) {
		return false
	}
	if p.Size < 0 {
		return false
	}
	return true
}

// String returns the string representation of the pointer
// https://github.com/git-lfs/git-lfs/blob/main/docs/spec.md#the-pointer
func (p LFSPointer) String() string {
	return fmt.Sprintf("%s\n%s%s\nsize %d\n", lfsPointerVersion, lfsPointerOIDPrefix, p.Oid, p.Size)
}

// RelativePath returns the relative storage path of the pointer
// https://github.com/git-lfs/git-lfs/blob/main/docs/spec.md#intercepting-git
func (p LFSPointer) RelativePath() string {
	if len(p.Oid) < 5 {
		return p.Oid
	}

	return path.Join(p.Oid[0:2], p.Oid[2:4], p.Oid)
}

// GenerateLFSPointer generates a pointer for arbitrary content
func GenerateLFSPointer(content io.Reader) (LFSPointer, error) {
	h := sha256.New()
	c, err := io.Copy(h, content)
	if err != nil {
		return LFSPointer{}, err
	}
	sum := h.Sum(nil)
	return LFSPointer{Oid: hex.EncodeToString(sum), Size: c}, nil
}
