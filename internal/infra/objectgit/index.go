package objectgit

import (
	"context"
	"crypto/sha1" //nolint:gosec // the format has it
	"encoding/binary"
	"slices"
	"sort"
)

const (
	idxMagic  = "\xfftOc\x00\x00\x00\x02"
	idxFanout = int64(len(idxMagic))
	idxNames  = idxFanout + 256*4
	// idxLarge marks an offset that is in the table of large ones.
	idxLarge = 1 << 31
)

// indexEntry says where in a pack an object is.
type indexEntry struct {
	oid    OID
	crc    uint32
	offset int64
}

// indexSize returns the size of the index for entries.
func indexSize(entries []indexEntry) int64 {
	n := idxNames + int64(len(entries))*28 + 40
	for _, e := range entries {
		if e.offset >= idxLarge {
			n += 8
		}
	}
	return n
}

// buildIndex returns the index (version 2) of a pack. It sorts entries.
func buildIndex(entries []indexEntry, packChecksum [20]byte) []byte {
	slices.SortFunc(entries, func(a, b indexEntry) int { return a.oid.Compare(b.oid) })
	p := make([]byte, 0, indexSize(entries))
	p = append(p, idxMagic...)
	n := 0
	for first := range 256 {
		for n < len(entries) && int(entries[n].oid[0]) == first {
			n++
		}
		p = binary.BigEndian.AppendUint32(p, uint32(n)) //nolint:gosec // a pack counts in 32 bits
	}
	for _, e := range entries {
		p = append(p, e.oid[:]...)
	}
	for _, e := range entries {
		p = binary.BigEndian.AppendUint32(p, e.crc)
	}
	var large []int64
	for _, e := range entries {
		offset := uint32(e.offset) //nolint:gosec // replaced if it doesn't fit
		if e.offset >= idxLarge {
			offset = idxLarge | uint32(len(large)) //nolint:gosec // as above
			large = append(large, e.offset)
		}
		p = binary.BigEndian.AppendUint32(p, offset)
	}
	for _, offset := range large {
		p = binary.BigEndian.AppendUint64(p, uint64(offset)) //nolint:gosec // never negative
	}
	p = append(p, packChecksum[:]...)
	sum := sha1.Sum(p) //nolint:gosec // the format has it
	return append(p, sum[:]...)
}

// index looks objects up in an index of count objects, and reads only the blocks that it
// needs for that.
type index struct {
	file
	count int64
}

// lowerBound returns the position of the first object whose ID isn't smaller than id, which
// is count if there is none.
func (x *index) lowerBound(ctx context.Context, id OID) (int64, error) {
	var head [idxNames]byte
	if err := x.readAt(ctx, head[:], 0); err != nil {
		return 0, err
	}
	fanout := func(n int) int64 { return int64(binary.BigEndian.Uint32(head[idxFanout+int64(n)*4:])) }
	if string(head[:idxFanout]) != idxMagic || fanout(255) != x.count {
		return 0, invalid("damaged index")
	}
	lo, hi := int64(0), fanout(int(id[0]))
	if id[0] > 0 {
		lo = fanout(int(id[0]) - 1)
	}
	if lo > hi || hi > x.count {
		return 0, invalid("damaged index")
	}
	var err error
	at := lo + int64(sort.Search(int(hi-lo), func(i int) bool {
		var found OID
		if err == nil {
			found, err = x.name(ctx, lo+int64(i))
		}
		return err != nil || found.Compare(id) >= 0
	}))
	return at, err
}

// name returns the ID of the object at a position.
func (x *index) name(ctx context.Context, at int64) (id OID, err error) {
	err = x.readAt(ctx, id[:], idxNames+at*20)
	return id, err
}

// find returns the offset of an object in the pack, and false if it isn't there.
func (x *index) find(ctx context.Context, id OID) (int64, bool, error) {
	at, err := x.lowerBound(ctx, id)
	if err != nil || at == x.count {
		return 0, false, err
	}
	if found, err := x.name(ctx, at); err != nil || found != id {
		return 0, false, err
	}
	var short [4]byte
	if err := x.readAt(ctx, short[:], idxNames+x.count*24+at*4); err != nil {
		return 0, false, err
	}
	offset := int64(binary.BigEndian.Uint32(short[:]))
	if offset >= idxLarge {
		var long [8]byte
		if err := x.readAt(ctx, long[:], idxNames+x.count*28+(offset-idxLarge)*8); err != nil {
			return 0, false, err
		}
		offset = int64(binary.BigEndian.Uint64(long[:])) //nolint:gosec // checked below
	}
	if offset < packHeaderSize {
		return 0, false, invalid("damaged index")
	}
	return offset, true, nil
}
