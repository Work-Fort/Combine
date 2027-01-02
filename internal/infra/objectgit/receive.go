package objectgit

import (
	"bytes"
	"cmp"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"path"
	"slices"
	"strings"

	"github.com/pjbgf/sha1cd"

	"github.com/Work-Fort/Combine/internal/domain"
)

// What the lists of a received pack take in memory, with room for how they grow.
const (
	entryMemory = 256 // for each object
	linkMemory  = 96  // for each object that another one needs
	memoryStep  = 256 // entries or links that are charged at a time
	// receiveMemory is for the buffers of every request.
	receiveMemory = 512 << 10
)

// ReceiveOptions say where a received pack belongs.
type ReceiveOptions struct {
	RepoID, Generation int64
	// PushID is part of the keys until the pack is published, so it must be new.
	PushID string
	// ReservationID is for the quota, which the caller commits or releases.
	ReservationID string
	// Base has the objects that the repository has already: the sender may leave them
	// out, and use them for deltas. It is nil if there are none.
	Base *View
	// Tips are objects that must exist after the push: the new targets of refs.
	Tips []OID
}

// Staged is a complete and checked pack that isn't published yet.
type Staged struct {
	// Objects is 0 if the pack is empty. Git sends one to create a ref for a commit that
	// the repository has. There is nothing to promote then.
	Objects int64
	// Pack is what Promote publishes. Record its keys before that.
	Pack domain.GitPack

	e         *Engine
	key, etag string // of the pending object
	idx       []byte
	mem       *lease
}

// Close gives the memory free. It deletes nothing: the caller has the keys.
func (s *Staged) Close() { s.mem.release() }

// StagingKeys returns the keys that Receive may store objects at.
func (e *Engine) StagingKeys(pushID string) []string {
	dir := path.Join(domain.PendingSegment, e.prefix, "git", pushID)
	return []string{dir + "/received.pack", dir + "/complete.pack"}
}

// Receive stores a pack below the pending prefix while it reads it, and checks it: that it
// is whole, that the repository has everything that its objects and the tips need, and that
// it stays within the limits. If the pack has deltas for objects that it leaves out, a copy
// that has them is stored as well, so that a published pack never needs another one.
func (e *Engine) Receive(ctx context.Context, in io.Reader, opts ReceiveOptions) (*Staged, error) {
	if opts.PushID == "" || opts.PushID == "." || opts.PushID == ".." || strings.Contains(opts.PushID, "/") {
		return nil, fmt.Errorf("invalid push ID %q", opts.PushID)
	}
	if b := opts.Base; b != nil && (b.e != e || b.repoID != opts.RepoID || b.generation != opts.Generation) {
		return nil, errors.New("the base objects are of another repository")
	}
	mem, err := e.acquire(ctx, receiveMemory+e.limits.UploadBytes)
	if err != nil {
		return nil, err
	}
	keys := e.StagingKeys(opts.PushID)
	r := &receiver{
		e: e, opts: opts, mem: mem, quota: quotaMeter{e: e, id: opts.ReservationID},
		byID: map[OID]int32{}, waiting: map[OID]int32{}, outside: map[OID]bool{}, needed: map[OID]struct{}{},
		file: file{e: e, key: keys[0], id: fileID{fort: e.prefix, repoID: opts.RepoID, generation: opts.Generation}},
	}
	s, err := r.receive(ctx, in, keys[1])
	if err != nil {
		mem.release()
		return nil, err
	}
	return s, nil
}

// entry is an object in the received pack.
type entry struct {
	offset, data, size int64 // data is where the compressed data starts
	oid, baseID        OID   // baseID is for a refDelta
	crc                uint32
	kind, typ          Type // as it is stored, and of the object, once it is known
	// Numbers of entries, starting with 1 so that 0 is none: the base of an ofsDelta, the
	// first ofsDelta for this entry, and the next delta with the same base.
	base, first, next int32
}

type receiver struct {
	e     *Engine
	opts  ReceiveOptions
	mem   *lease
	quota quotaMeter
	file  file // the received pack

	entries  []entry // by offset
	checksum [checksumSize]byte
	size     int64
	inflated int64
	byID     map[OID]int32 // number of the entry, starting with 0
	// waiting has the first refDelta for each base that wasn't seen yet.
	waiting map[OID]int32
	// outside are bases that only the repository has.
	outside map[OID]bool
	needed  map[OID]struct{}
}

func (r *receiver) receive(ctx context.Context, in io.Reader, completeKey string) (*Staged, error) {
	info, err := r.e.upload(ctx, r.file.key, func(w io.Writer) error { return r.scan(ctx, in, w) })
	if err != nil {
		return nil, err
	}
	// Unlike a published pack, this one could be replaced by a push with the same ID.
	r.file.id.pack = r.file.key + " " + info.ETag
	s := &Staged{e: r.e, key: r.file.key, etag: info.ETag, mem: r.mem}
	if len(r.entries) > 0 {
		if err := r.resolve(ctx); err != nil {
			return nil, err
		}
		if err := r.checkDepths(); err != nil {
			return nil, err
		}
	}
	if err := r.checkConnected(ctx); err != nil {
		return nil, err
	}
	if len(r.entries) == 0 {
		r.mem.release()
		return s, nil
	}

	// The lists are still charged, so this needs less than it seems.
	index := make([]indexEntry, 0, len(r.entries)+len(r.outside))
	for _, e := range r.entries {
		index = append(index, indexEntry{e.oid, e.crc, e.offset})
	}
	if len(r.outside) > 0 {
		added, err := r.complete(ctx, s, completeKey)
		if err != nil {
			return nil, err
		}
		index = append(index, added...)
	}
	idxSize := indexSize(index)
	if err := r.mem.grow(idxSize); err != nil {
		return nil, err
	}
	if err := r.quota.ensure(ctx, r.size+idxSize); err != nil {
		return nil, err
	}
	s.idx = buildIndex(index, r.checksum)
	r.mem.shrink(r.mem.held - idxSize)

	id := hex.EncodeToString(r.checksum[:])
	s.Objects = int64(len(index))
	s.Pack = domain.GitPack{RepoID: r.opts.RepoID, Generation: r.opts.Generation, ID: id, Size: r.size, ObjectCount: s.Objects}
	s.Pack.PackKey, s.Pack.IdxKey = r.e.PackKeys(r.opts.RepoID, r.opts.Generation, id)
	return s, nil
}

func (r *receiver) addInflated(n int64) error {
	if err := r.e.checkInflated(n); err != nil {
		return err
	}
	r.inflated += n
	return r.e.checkInflated(r.inflated)
}

// scan reads the whole pack once. It makes the IDs of all objects that are no deltas.
func (r *receiver) scan(ctx context.Context, in io.Reader, out io.Writer) error {
	s := newPackStream(in, out, func(total int64) error {
		if most := r.e.limits.MaxPackBytes; most > 0 && total > most {
			return fmt.Errorf("%w: pack is larger than %d bytes", domain.ErrGitLimit, most)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return r.quota.ensure(ctx, total)
	})
	var head [packHeaderSize]byte
	if _, err := io.ReadFull(s, head[:]); err != nil {
		return err
	}
	if string(head[:4]) != packMagic || binary.BigEndian.Uint32(head[4:]) != packVersion {
		return invalid("no pack of version %d", packVersion)
	}
	count := int64(binary.BigEndian.Uint32(head[8:]))
	if most := r.e.limits.MaxObjects; most > 0 && count > most {
		return fmt.Errorf("%w: pack has %d objects, more than %d", domain.ErrGitLimit, count, most)
	}
	if count >= math.MaxInt32 {
		return fmt.Errorf("%w: pack has %d objects", domain.ErrGitLimit, count)
	}
	sc := scanner{packStream: s, buf: make([]byte, 32<<10)}
	for i := range count {
		if i%memoryStep == 0 {
			if err := r.mem.grow(memoryStep * entryMemory); err != nil {
				return err
			}
		}
		if err := r.scanEntry(&sc); err != nil {
			return fmt.Errorf("object %d of the pack: %w", i+1, err)
		}
	}
	var err error
	r.checksum, err = s.finish()
	r.size = s.offset
	return err
}

// scanner has what scanEntry uses again for every object.
type scanner struct {
	*packStream
	z   io.ReadCloser
	buf []byte
}

// inflate starts to inflate the data that comes next.
func (s *scanner) inflate() (err error) {
	if s.z == nil {
		s.z, err = zlib.NewReader(s.packStream)
	} else {
		err = s.z.(zlib.Resetter).Reset(s.packStream, nil)
	}
	return inflateError(err)
}

// copy writes exactly size bytes of the data to w, and reads to its end.
func (s *scanner) copy(w io.Writer, size int64) error {
	n, err := io.CopyBuffer(w, io.LimitReader(s.z, size+1), s.buf)
	if err != nil {
		return inflateError(err)
	}
	if n != size {
		return invalid("an object is not as long as it says")
	}
	return nil
}

func (r *receiver) scanEntry(s *scanner) error {
	s.startEntry()
	e := entry{offset: s.offset}
	h, err := readEntryHeader(s)
	if err != nil {
		return err
	}
	e.data, e.size, e.kind = s.offset, h.size, h.typ
	if err := r.addInflated(h.size); err != nil {
		return err
	}
	if err := s.inflate(); err != nil {
		return err
	}
	number := int32(len(r.entries)) //nolint:gosec // scan checks the count
	switch h.typ {
	case Blob:
		hash := newObjectHash(Blob, h.size)
		if err := s.copy(hash, h.size); err != nil {
			return err
		}
		e.typ = Blob
		if e.oid, err = checkedSum(hash); err != nil {
			return err
		}
	case Commit, Tree, Tag:
		if err := r.mem.grow(h.size); err != nil {
			return err
		}
		// The buffer grows with the data: the size may be a lie.
		var data bytes.Buffer
		if err := s.copy(&data, h.size); err != nil {
			return err
		}
		e.typ = h.typ
		if e.oid, err = hashObject(h.typ, data.Bytes()); err != nil {
			return err
		}
		if err := r.addLinks(h.typ, data.Bytes()); err != nil {
			return err
		}
		r.mem.shrink(h.size)
	case ofsDelta, refDelta:
		head := make([]byte, min(h.size, maxDeltaSizes))
		if _, err := io.ReadFull(s.z, head); err != nil {
			return inflateError(err)
		}
		_, result, _, err := deltaSizes(head)
		if err != nil {
			return err
		}
		if err := r.addInflated(result); err != nil {
			return err
		}
		if err := s.copy(io.Discard, h.size-int64(len(head))); err != nil {
			return err
		}
		if h.typ == refDelta {
			e.baseID, e.next = h.base, r.waiting[h.base]
			r.waiting[h.base] = number + 1
			break
		}
		base, ok := slices.BinarySearchFunc(r.entries, e.offset-h.back, func(e entry, at int64) int { return cmp.Compare(e.offset, at) })
		if !ok {
			return invalid("delta without a base")
		}
		e.base, e.next = int32(base)+1, r.entries[base].first //nolint:gosec // as above
		r.entries[base].first = number + 1
	}
	e.crc = s.endEntry()
	r.entries = append(r.entries, e)
	if e.typ != 0 {
		return r.identify(number)
	}
	return nil
}

func (r *receiver) addLinks(t Type, data []byte) error {
	return links(t, data, func(id OID) error {
		if _, ok := r.needed[id]; ok {
			return nil
		}
		if len(r.needed)%memoryStep == 0 {
			if err := r.mem.grow(memoryStep * linkMemory); err != nil {
				return err
			}
		}
		r.needed[id] = struct{}{}
		return nil
	})
}

// identify records the ID of an entry.
func (r *receiver) identify(number int32) error {
	id := r.entries[number].oid
	if _, ok := r.byID[id]; ok {
		return invalid("the pack has %s twice", id)
	}
	r.byID[id] = number
	// It was taken for a base that the pack leaves out, until now.
	delete(r.outside, id)
	return nil
}

// resolve makes the IDs of all deltas.
func (r *receiver) resolve(ctx context.Context) error {
	for i := range r.entries {
		e := &r.entries[i]
		if !e.kind.isObject() || e.first == 0 && r.waiting[e.oid] == 0 {
			continue
		}
		if err := r.mem.grow(e.size); err != nil {
			return err
		}
		data, err := r.file.inflate(ctx, e.data, e.size)
		if err != nil {
			return err
		}
		if err := r.resolveDeltasOf(ctx, r.newBase(e.typ, data, e.oid, e.first, 0)); err != nil {
			return err
		}
	}
	// What is left needs bases from the repository. Each one can make further objects
	// known, which others wait for.
	for len(r.waiting) > 0 {
		found := false
		ids := slices.SortedFunc(maps.Keys(r.waiting), OID.Compare)
		for _, id := range ids {
			if r.waiting[id] == 0 {
				continue
			}
			if r.opts.Base == nil {
				break
			}
			o, err := r.opts.Base.readWith(ctx, id, r.mem)
			if errors.Is(err, domain.ErrGitObjectNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			found = true
			r.outside[id] = true
			if err := r.resolveDeltasOf(ctx, r.newBase(o.Type, o.Data, id, 0, 0)); err != nil {
				return err
			}
		}
		if !found {
			return fmt.Errorf("%w: no base %s for a delta", domain.ErrGitPackIncomplete, ids[0])
		}
	}
	return nil
}

// A deltaBase is an object whose deltas are being resolved. Its data is charged.
type deltaBase struct {
	typ      Type
	data     []byte
	depth    int
	ofs, ref int32 // numbers of the next deltas for it, as in entry
}

func (r *receiver) newBase(t Type, data []byte, id OID, first int32, depth int) deltaBase {
	b := deltaBase{typ: t, data: data, depth: depth, ofs: first, ref: r.waiting[id]}
	delete(r.waiting, id)
	return b
}

// resolveDeltasOf makes all objects that come from root. A base is given free before its
// last delta goes on, so a long chain has only two objects in memory.
func (r *receiver) resolveDeltasOf(ctx context.Context, root deltaBase) error {
	stack := []deltaBase{root}
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		top := &stack[len(stack)-1]
		next := &top.ofs
		if *next == 0 {
			next = &top.ref
		}
		number := *next - 1
		e := &r.entries[number]
		*next = e.next

		depth := top.depth + 1
		if err := r.e.checkDepth(depth); err != nil {
			return err
		}
		if err := r.mem.grow(e.size); err != nil {
			return err
		}
		delta, err := r.file.inflate(ctx, e.data, e.size)
		if err != nil {
			return err
		}
		_, size, _, err := deltaSizes(delta)
		if err != nil {
			return err
		}
		if err := r.mem.grow(size); err != nil {
			return err
		}
		data, err := applyDelta(top.data, delta)
		if err != nil {
			return err
		}
		r.mem.shrink(e.size)
		e.typ = top.typ
		if top.ofs == 0 && top.ref == 0 {
			r.mem.shrink(int64(len(top.data)))
			stack[len(stack)-1] = deltaBase{}
			stack = stack[:len(stack)-1]
		}

		if e.oid, err = hashObject(e.typ, data); err != nil {
			return err
		}
		if err := r.identify(number); err != nil {
			return err
		}
		if err := r.addLinks(e.typ, data); err != nil {
			return err
		}
		if b := r.newBase(e.typ, data, e.oid, e.first, depth); b.ofs != 0 || b.ref != 0 {
			stack = append(stack, b)
		} else {
			r.mem.shrink(size)
		}
	}
	return nil
}

// checkDepths follows every delta to its base like a reader of the complete pack will. An
// object that was first taken from the repository can turn up in the pack later, so the
// order of resolving doesn't show how deep a delta is, or whether it ends at all.
func (r *receiver) checkDepths() error {
	depths := make([]int32, len(r.entries)) // plus 1, so that 0 is unknown
	var path []int32
	for i := range r.entries {
		at, depth := int32(i), int32(0) //nolint:gosec // scan checks the count
		for path = path[:0]; ; {
			if depths[at] != 0 {
				depth = depths[at]
				break
			}
			if len(path) == len(r.entries) {
				return invalid("deltas go round in circles")
			}
			path = append(path, at)
			e := &r.entries[at]
			if e.kind.isObject() {
				break
			}
			if e.kind == ofsDelta {
				at = e.base - 1
				continue
			}
			base, ok := r.byID[e.baseID]
			if !ok {
				depth = 1 // the base is added to the pack as a whole
				break
			}
			at = base
		}
		for _, number := range slices.Backward(path) {
			depth++
			depths[number] = depth
		}
		if err := r.e.checkDepth(int(depths[i]) - 1); err != nil {
			return err
		}
	}
	return nil
}

// checkConnected checks that nothing is missing. What the repository has is complete.
func (r *receiver) checkConnected(ctx context.Context) error {
	var outside []OID
	check := func(id OID) {
		if _, ok := r.byID[id]; !ok && !r.outside[id] {
			outside = append(outside, id)
		}
	}
	for id := range r.needed {
		check(id)
	}
	for _, id := range r.opts.Tips {
		check(id)
	}
	slices.SortFunc(outside, OID.Compare) // neighbours are in the same block of an index
	for _, id := range outside {
		ok := false
		if r.opts.Base != nil {
			var err error
			if ok, err = r.opts.Base.Has(ctx, id); err != nil {
				return err
			}
		}
		if !ok {
			return fmt.Errorf("%w: %s", domain.ErrGitPackIncomplete, id)
		}
	}
	return nil
}

// complete stores a copy of the received pack with the bases from the repository at its
// end, and returns these.
func (r *receiver) complete(ctx context.Context, s *Staged, key string) ([]indexEntry, error) {
	var w *PackWriter
	info, err := r.e.upload(ctx, key, func(out io.Writer) (err error) {
		var total int64
		metered := writerFunc(func(p []byte) (int, error) {
			total += int64(len(p))
			if err := r.quota.ensure(ctx, total); err != nil {
				return 0, err
			}
			return out.Write(p)
		})
		count := len(r.entries) + len(r.outside)
		if w, err = NewPackWriter(metered, uint32(count)); err != nil { //nolint:gosec // scan checks the count
			return err
		}
		if err := r.copyEntries(ctx, w); err != nil {
			return err
		}
		for _, id := range slices.SortedFunc(maps.Keys(r.outside), OID.Compare) {
			o, err := r.opts.Base.readWith(ctx, id, r.mem)
			if err != nil {
				return err
			}
			size := int64(len(o.Data))
			if _, err := w.WriteObject(o.Type, size, bytes.NewReader(o.Data)); err != nil {
				return err
			}
			r.mem.shrink(size)
		}
		r.checksum, err = w.Close()
		return err
	})
	if err != nil {
		return nil, err
	}
	s.key, s.etag, r.size = key, info.ETag, w.offset
	return w.entries, nil
}

// copyEntries copies the entries of the received pack as they are, and checks that they
// still are what was received.
func (r *receiver) copyEntries(ctx context.Context, w *PackWriter) error {
	length := r.size - packHeaderSize - checksumSize
	o, err := r.e.store.GetObjectRange(ctx, r.file.key, packHeaderSize, length)
	if err != nil {
		return err
	}
	defer o.Body.Close()
	sum := sha1cd.New()
	sum.Write(packHeader(uint32(len(r.entries)))) //nolint:gosec // scan checks the count
	if _, err := io.Copy(io.MultiWriter(packOutput{w}, sum), o.Body); err != nil {
		return err
	}
	if got, err := checkedSum(sum); err != nil || got != r.checksum {
		return fmt.Errorf("%w: the received pack was not read back as it is", domain.ErrObjectStoreUnavailable)
	}
	w.left -= uint32(len(r.entries)) //nolint:gosec // as above
	return nil
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// Promote copies the pack and its index to where they stay. It can be repeated, also after
// another process did it. The pack belongs to the repository only once
// domain.GitStateStore.PublishGitPack recorded it.
func (s *Staged) Promote(ctx context.Context) (*domain.GitPack, error) {
	if s.Objects == 0 {
		return nil, errors.New("an empty pack can't be published")
	}
	pack := s.Pack
	err := s.e.ensure(ctx, pack.PackKey, pack.Size, func() error {
		_, err := s.e.store.CopyObject(ctx, s.key, pack.PackKey, domain.CopyObjectOptions{SourceIfMatch: s.etag})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("publish git pack: %w", err)
	}
	size := int64(len(s.idx))
	err = s.e.ensure(ctx, pack.IdxKey, size, func() error {
		_, err := s.e.store.PutObject(ctx, pack.IdxKey, bytes.NewReader(s.idx), size, domain.PutObjectOptions{CreateOnly: true})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("publish git pack index: %w", err)
	}
	return &pack, nil
}

// ensure stores an object unless it is there. The keys have the checksum of the pack or are
// used once, so whatever is there has the same content. An error can mean that only the answer got lost.
func (e *Engine) ensure(ctx context.Context, key string, size int64, store func() error) error {
	exists := func() (bool, error) {
		info, err := e.store.HeadObject(ctx, key)
		if errors.Is(err, domain.ErrObjectNotFound) {
			return false, nil
		}
		if err == nil && info.Size != size {
			return false, fmt.Errorf("%s has %d bytes, not %d", key, info.Size, size)
		}
		return err == nil, err
	}
	if ok, err := exists(); err != nil || ok {
		return err
	}
	err := store()
	if err == nil || ctx.Err() != nil {
		return err
	}
	if ok, headErr := exists(); headErr == nil && ok {
		return nil
	}
	return err
}
