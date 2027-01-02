package objectgit

import (
	"bytes"
	"encoding/hex"
	"hash"
	"io"
	"strconv"

	"github.com/pjbgf/sha1cd"
)

// OID is the SHA-1 ID of a Git object.
type OID [20]byte

// ParseOID returns false unless s is a full ID.
func ParseOID(s string) (id OID, ok bool) {
	if len(s) != 2*len(id) {
		return id, false
	}
	_, err := hex.Decode(id[:], []byte(s))
	return id, err == nil
}

func (id OID) String() string { return hex.EncodeToString(id[:]) }

// Compare orders IDs like an index does.
func (id OID) Compare(other OID) int { return bytes.Compare(id[:], other[:]) }

// Type is the type of an entry in a pack.
type Type uint8

// The types of Git objects, and the two kinds of deltas that an entry can be instead.
const (
	Commit   Type = 1
	Tree     Type = 2
	Blob     Type = 3
	Tag      Type = 4
	ofsDelta Type = 6
	refDelta Type = 7
)

func (t Type) isObject() bool { return t >= Commit && t <= Tag }

func (t Type) String() string {
	switch t {
	case Commit:
		return "commit"
	case Tree:
		return "tree"
	case Blob:
		return "blob"
	case Tag:
		return "tag"
	case ofsDelta, refDelta:
		return "delta"
	}
	return "unknown"
}

// checkedSum returns the SHA-1 of what was written to a hash of sha1cd. Like Git, it
// refuses data that is made to have the same one as other data.
func checkedSum(h hash.Hash) ([20]byte, error) {
	sum, collision := h.(sha1cd.CollisionResistantHash).CollisionResistantSum(nil)
	if collision {
		return [20]byte{}, invalid("data is made for a SHA-1 collision")
	}
	return [20]byte(sum), nil
}

// newObjectHash returns the hash that gives an object its ID, for checkedSum.
func newObjectHash(t Type, size int64) hash.Hash {
	h := sha1cd.New()
	h.Write([]byte(t.String() + " " + strconv.FormatInt(size, 10) + "\x00"))
	return h
}

func hashObject(t Type, data []byte) (OID, error) {
	h := newObjectHash(t, int64(len(data)))
	h.Write(data)
	return checkedSum(h)
}

// links calls fn for the objects that an object needs. A commit in another repository,
// which a tree can name as a submodule, isn't one.
func links(t Type, data []byte, fn func(OID) error) error {
	// header reads a line like "parent <ID>".
	header := func(name string) (id OID, ok bool) {
		rest, ok := bytes.CutPrefix(data, []byte(name+" "))
		if !ok || len(rest) < 41 || rest[40] != '\n' {
			return id, false
		}
		if id, ok = ParseOID(string(rest[:40])); ok {
			data = rest[41:]
		}
		return id, ok
	}
	switch t {
	case Commit:
		tree, ok := header("tree")
		if !ok {
			return invalid("commit without a tree")
		}
		if err := fn(tree); err != nil {
			return err
		}
		for bytes.HasPrefix(data, []byte("parent ")) {
			parent, ok := header("parent")
			if !ok {
				return invalid("commit with a bad parent")
			}
			if err := fn(parent); err != nil {
				return err
			}
		}
	case Tag:
		object, ok := header("object")
		if !ok {
			return invalid("tag without an object")
		}
		return fn(object)
	case Tree:
		for len(data) > 0 {
			mode, rest, ok := bytes.Cut(data, []byte(" "))
			name, rest, named := bytes.Cut(rest, []byte{0})
			if !ok || !named || len(mode) == 0 || len(name) == 0 || len(rest) < len(OID{}) {
				return invalid("damaged tree")
			}
			if string(mode) != "160000" {
				if err := fn(OID(rest[:20])); err != nil {
					return err
				}
			}
			data = rest[20:]
		}
	}
	return nil
}

// entryHeader is what comes before the compressed data of an entry.
type entryHeader struct {
	typ Type
	// size is that of the object or delta, without compression.
	size int64
	// back is how far before the entry its base is, for an ofsDelta.
	back int64
	// base is for a refDelta.
	base OID
}

func readEntryHeader(r io.ByteReader) (h entryHeader, err error) {
	b, err := r.ReadByte()
	if err != nil {
		return h, err
	}
	h.typ, h.size = Type(b>>4&7), int64(b&15)
	for shift := 4; b&0x80 != 0; shift += 7 {
		if b, err = r.ReadByte(); err != nil {
			return h, err
		}
		if shift > 55 {
			return h, invalid("size of an object is too large")
		}
		h.size |= int64(b&0x7f) << shift
	}
	switch {
	case h.typ.isObject():
	case h.typ == ofsDelta:
		if b, err = r.ReadByte(); err != nil {
			return h, err
		}
		h.back = int64(b & 0x7f)
		for b&0x80 != 0 {
			if b, err = r.ReadByte(); err != nil {
				return h, err
			}
			if h.back >= 1<<54 {
				return h, invalid("offset of a base is too large")
			}
			h.back = (h.back+1)<<7 | int64(b&0x7f)
		}
	case h.typ == refDelta:
		for i := range h.base {
			if h.base[i], err = r.ReadByte(); err != nil {
				return h, err
			}
		}
	default:
		return h, invalid("unknown type %d", h.typ)
	}
	return h, nil
}

// appendEntryHeader writes the header of an object that is no delta.
func appendEntryHeader(p []byte, t Type, size int64) []byte {
	b := byte(t)<<4 | byte(size&15)
	for size >>= 4; size > 0; size >>= 7 {
		p = append(p, b|0x80)
		b = byte(size & 0x7f)
	}
	return append(p, b)
}

// maxDeltaSizes is the most that the two sizes at the start of a delta take.
const maxDeltaSizes = 20

// deltaSizes reads the sizes of the base and of the result, and returns what follows.
func deltaSizes(delta []byte) (base, result int64, rest []byte, err error) {
	for _, size := range []*int64{&base, &result} {
		for shift := 0; ; shift += 7 {
			if len(delta) == 0 || shift > 56 {
				return 0, 0, nil, invalid("damaged delta")
			}
			b := delta[0]
			delta = delta[1:]
			*size |= int64(b&0x7f) << shift
			if b&0x80 == 0 {
				break
			}
		}
	}
	return base, result, delta, nil
}

// deltaOps calls insert and copyBase for the steps of a delta.
func deltaOps(ops []byte, insert func([]byte), copyBase func(offset, size int64) error) error {
	for len(ops) > 0 {
		op := ops[0]
		ops = ops[1:]
		if op == 0 {
			return invalid("damaged delta")
		}
		if op&0x80 == 0 {
			if int(op) > len(ops) {
				return invalid("damaged delta")
			}
			insert(ops[:op])
			ops = ops[op:]
			continue
		}
		var v int64
		for i := range 7 {
			if op>>i&1 != 0 {
				if len(ops) == 0 {
					return invalid("damaged delta")
				}
				v |= int64(ops[0]) << (8 * i)
				ops = ops[1:]
			}
		}
		offset, size := v&0xffffffff, v>>32
		if size == 0 {
			size = 0x10000
		}
		if err := copyBase(offset, size); err != nil {
			return err
		}
	}
	return nil
}

// applyDelta returns the object that delta makes of base. It allocates nothing unless the
// result is as large as the delta says.
func applyDelta(base, delta []byte) ([]byte, error) {
	baseSize, size, ops, err := deltaSizes(delta)
	if err != nil {
		return nil, err
	}
	if baseSize != int64(len(base)) {
		return nil, invalid("delta for another base")
	}
	var total int64
	err = deltaOps(ops, func(p []byte) { total += int64(len(p)) }, func(offset, n int64) error {
		if offset+n > baseSize {
			return invalid("delta copies from outside its base")
		}
		if total += n; total > size {
			return invalid("delta makes more than it says")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if total != size {
		return nil, invalid("delta makes another size than it says")
	}
	result := make([]byte, 0, size)
	err = deltaOps(ops, func(p []byte) { result = append(result, p...) }, func(offset, n int64) error {
		result = append(result, base[offset:offset+n]...)
		return nil
	})
	return result, err
}
