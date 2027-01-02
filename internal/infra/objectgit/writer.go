package objectgit

import (
	"compress/flate"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"

	"github.com/pjbgf/sha1cd"
)

const (
	packMagic      = "PACK"
	packVersion    = 2
	packHeaderSize = 12
	checksumSize   = 20
)

// PackWriter writes a pack without deltas, one object after the other.
type PackWriter struct {
	w       io.Writer
	sum     hash.Hash
	crc     uint32
	offset  int64
	left    uint32
	deflate *zlib.Writer
	entries []indexEntry
	err     error // after which the pack is useless
}

// NewPackWriter starts a pack of count objects.
func NewPackWriter(w io.Writer, count uint32) (*PackWriter, error) {
	p := &PackWriter{w: w, sum: sha1cd.New(), left: count}
	p.deflate = zlib.NewWriter(packOutput{p})
	_, err := packOutput{p}.Write(packHeader(count))
	return p, err
}

func packHeader(count uint32) []byte {
	head := binary.BigEndian.AppendUint32([]byte(packMagic), packVersion)
	return binary.BigEndian.AppendUint32(head, count)
}

// packOutput is where the bytes of a pack go.
type packOutput struct{ p *PackWriter }

func (o packOutput) Write(b []byte) (int, error) {
	n, err := o.p.w.Write(b)
	o.p.sum.Write(b[:n])
	o.p.crc = crc32.Update(o.p.crc, crc32.IEEETable, b[:n])
	o.p.offset += int64(n)
	if err != nil {
		o.p.err = err
	}
	return n, err
}

// WriteObject adds an object with the size bytes that it reads from data.
func (p *PackWriter) WriteObject(t Type, size int64, data io.Reader) (OID, error) {
	if p.err != nil {
		return OID{}, p.err
	}
	if !t.isObject() || size < 0 {
		return OID{}, fmt.Errorf("can't write a %s of %d bytes", t, size)
	}
	if p.left == 0 {
		return OID{}, errors.New("more objects than announced")
	}
	id, err := p.writeObject(t, size, data)
	if err != nil {
		p.err = err
	}
	return id, err
}

func (p *PackWriter) writeObject(t Type, size int64, data io.Reader) (OID, error) {
	p.left--
	p.crc = 0
	e := indexEntry{offset: p.offset}
	if _, err := (packOutput{p}).Write(appendEntryHeader(nil, t, size)); err != nil {
		return OID{}, err
	}
	p.deflate.Reset(packOutput{p})
	h := newObjectHash(t, size)
	if n, err := io.Copy(io.MultiWriter(p.deflate, h), io.LimitReader(data, size)); err != nil {
		return OID{}, err
	} else if n != size {
		return OID{}, io.ErrUnexpectedEOF
	}
	if err := p.deflate.Close(); err != nil {
		return OID{}, err
	}
	id, err := checkedSum(h)
	if err != nil {
		return OID{}, err
	}
	e.oid, e.crc = id, p.crc
	p.entries = append(p.entries, e)
	return e.oid, nil
}

// Close ends the pack and returns its checksum. It doesn't close the writer below.
func (p *PackWriter) Close() (checksum [checksumSize]byte, err error) {
	if p.err != nil {
		return checksum, p.err
	}
	if p.left != 0 {
		return checksum, fmt.Errorf("%d objects fewer than announced", p.left)
	}
	if checksum, err = checkedSum(p.sum); err != nil {
		return checksum, err
	}
	_, err = p.w.Write(checksum[:])
	p.offset += checksumSize
	p.err = errors.New("pack is closed")
	return checksum, err
}

// Index returns the index of the pack, after Close.
func (p *PackWriter) Index(checksum [checksumSize]byte) []byte {
	return buildIndex(p.entries, checksum)
}

func isFlateError(err error) bool {
	var damaged flate.CorruptInputError
	return errors.As(err, &damaged)
}
