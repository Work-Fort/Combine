package revisionfiles

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	bundleSignature = "# v2 git bundle\n"
	// maxBundleHeader is plenty for the one ref and prerequisite that are allowed.
	maxBundleHeader = 1 << 20
	packTrailer     = 20 // a SHA-1
)

// errMalformed is the refusal of bytes that aren't a Git bundle that Combine can read.
func errMalformed(why string) error {
	return &domain.TransferError{Reason: domain.TransferInvalidRequest, Field: "bundle", Cause: errors.New(why)}
}

// readHeader reads the header of a bundle and returns the length of it.
func readHeader(r io.Reader, b *domain.TransferBundle) (int64, error) {
	br := bufio.NewReader(io.LimitReader(r, maxBundleHeader))
	var length int64
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return 0, errMalformed("no complete bundle header")
		}
		length += int64(len(line))
		if length == int64(len(line)) {
			if line != bundleSignature {
				return 0, errMalformed("not a version 2 Git bundle")
			}
			continue
		}
		if line == "\n" {
			return length, nil
		}
		line = strings.TrimSuffix(line, "\n")
		rest, isBase := strings.CutPrefix(line, "-")
		id, name, named := strings.Cut(rest, " ")
		switch {
		case !fullID.MatchString(id) || !isBase && (!named || name == ""):
			return 0, errMalformed("a line of the bundle header is wrong")
		case isBase:
			b.Prerequisites = append(b.Prerequisites, id)
		default:
			b.Refs = append(b.Refs, id)
		}
	}
}

// counter counts what was read from a buffered reader. It reads single bytes too, so that
// zlib takes no more than it needs.
type counter struct {
	r *bufio.Reader
	n int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (c *counter) ReadByte() (byte, error) {
	b, err := c.r.ReadByte()
	if err == nil {
		c.n++
	}
	return b, err
}

// scanPack reads a whole pack without keeping any of it, and counts the objects and the
// bytes they have without compression and deltas. It stops at the limits, so that Git
// never gets a pack that unpacks to more. It returns the length of the pack.
func scanPack(r io.Reader, b *domain.TransferBundle, lim domain.TransferLimits) (int64, error) {
	c := &counter{r: bufio.NewReaderSize(r, 1<<16)}
	var head [12]byte
	if _, err := io.ReadFull(c, head[:]); err != nil || !bytes.Equal(head[:8], []byte("PACK\x00\x00\x00\x02")) {
		return 0, errMalformed("not a version 2 pack")
	}
	count := binary.BigEndian.Uint32(head[8:])
	if int64(count) > int64(lim.Objects) {
		return 0, domain.RefuseTransfer(domain.TransferLimitExceeded, domain.TransferLimitObjects)
	}
	b.ObjectCount = int(count)
	var inflated int64 // also the deltas themselves are limited
	for range count {
		size, err := scanObject(c, lim.DecompressedBytes-max(inflated, b.DecompressedBytes))
		if err != nil {
			return 0, err
		}
		inflated += size.inflated
		b.DecompressedBytes += size.object
		if max(inflated, b.DecompressedBytes) > lim.DecompressedBytes || b.DecompressedBytes < 0 {
			return 0, domain.RefuseTransfer(domain.TransferLimitExceeded, domain.TransferLimitDecompressed)
		}
	}
	if n, err := io.CopyN(io.Discard, c, packTrailer+1); err != io.EOF || n != packTrailer {
		return 0, errMalformed("the pack has a wrong end")
	}
	return c.n, nil
}

type objectSize struct{ inflated, object int64 }

const (
	packOffsetDelta = 6
	packRefDelta    = 7
)

// scanObject reads one object of a pack, which may inflate to at most limit bytes.
func scanObject(c *counter, limit int64) (objectSize, error) {
	var s objectSize
	bad := func(err error) (objectSize, error) {
		return s, errMalformed(fmt.Sprintf("an object of the pack is wrong: %v", err))
	}
	first, err := c.ReadByte()
	if err != nil {
		return bad(err)
	}
	kind, size := first>>4&7, uint64(first&15)
	if first&0x80 != 0 {
		more, err := readVarint(c)
		if err != nil || more > 1<<58 {
			return bad(errors.New("size"))
		}
		size |= more << 4
	}
	switch kind {
	case 1, 2, 3, 4:
	case packOffsetDelta:
		for {
			b, err := c.ReadByte()
			if err != nil {
				return bad(err)
			}
			if b&0x80 == 0 {
				break
			}
		}
	case packRefDelta:
		if _, err := io.CopyN(io.Discard, c, 20); err != nil {
			return bad(err)
		}
	default:
		return bad(errors.New("type"))
	}
	if limit < 0 || size > uint64(limit) {
		return s, domain.RefuseTransfer(domain.TransferLimitExceeded, domain.TransferLimitDecompressed)
	}
	s.inflated, s.object = int64(size), int64(size)
	z, err := zlib.NewReader(c)
	if err != nil {
		return bad(err)
	}
	defer z.Close()                                                           //nolint:errcheck
	content := &counter{r: bufio.NewReader(io.LimitReader(z, int64(size)+1))} // one more, to see a wrong size
	if kind == packOffsetDelta || kind == packRefDelta {
		// A delta starts with the sizes of its base and of its result.
		if _, err := readVarint(content); err != nil {
			return bad(err)
		}
		result, err := readVarint(content)
		if err != nil {
			return bad(err)
		}
		if result > uint64(limit) {
			return s, domain.RefuseTransfer(domain.TransferLimitExceeded, domain.TransferLimitDecompressed)
		}
		s.object = int64(result)
	}
	if _, err := io.Copy(io.Discard, content); err != nil {
		return bad(err)
	}
	if content.n != int64(size) {
		return bad(errors.New("size"))
	}
	return s, nil
}

// readVarint reads a number of at most 63 bits, its lowest bits first.
func readVarint(r io.ByteReader) (uint64, error) {
	var n uint64
	for shift := uint(0); shift < 63; shift += 7 {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		n |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return n, nil
		}
	}
	return 0, errors.New("number too large")
}

// scanBundle reads the header and pack of a bundle file. It leaves f at the pack, and
// returns the length of that.
func scanBundle(f *os.File, b *domain.TransferBundle, base, head string, lim domain.TransferLimits) (int64, error) {
	header, err := readHeader(f, b)
	if err != nil {
		return 0, err
	}
	if err := b.CheckEnvelope(base, head, lim); err != nil {
		return 0, err
	}
	if _, err := f.Seek(header, io.SeekStart); err != nil {
		return 0, err
	}
	length, err := scanPack(f, b, lim)
	if err != nil {
		return 0, err
	}
	_, err = f.Seek(header, io.SeekStart)
	return length, err
}
