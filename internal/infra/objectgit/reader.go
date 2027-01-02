package objectgit

import (
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"hash"
	"io"

	"github.com/Work-Fort/Combine/internal/domain"
)

// View reads the objects of some packs of one generation of a repository. What it can see
// never changes, also when packs are published later. It is safe for concurrent use.
type View struct {
	e                  *Engine
	repoID, generation int64
	packs              []*pack
}

type pack struct {
	file
	idx index
}

// Object is a Git object in memory. Close gives its memory free for other requests.
type Object struct {
	ID   OID
	Type Type
	Data []byte

	mem *lease
}

// Close must be called once Data isn't used anymore.
func (o *Object) Close() { o.mem.release() }

// View returns a view of packs, all of which must be of this generation of the repository.
func (e *Engine) View(repoID, generation int64, packs []domain.GitPack) (*View, error) {
	v := &View{e: e, repoID: repoID, generation: generation}
	for _, p := range packs {
		if p.RepoID != repoID || p.Generation != generation {
			return nil, fmt.Errorf("pack %s is of another repository", p.ID)
		}
		id := fileID{fort: e.prefix, repoID: repoID, generation: generation, pack: p.ID, kind: packFile}
		idx := id
		idx.kind = idxFile
		v.packs = append(v.packs, &pack{
			file: file{e: e, id: id, key: p.PackKey},
			idx:  index{file: file{e: e, id: idx, key: p.IdxKey}, count: p.ObjectCount},
		})
	}
	return v, nil
}

func (v *View) find(ctx context.Context, id OID) (*pack, int64, error) {
	for _, p := range v.packs {
		offset, ok, err := p.idx.find(ctx, id)
		if err != nil {
			return nil, 0, fmt.Errorf("look up %s in pack %s: %w", id, p.id.pack, err)
		}
		if ok {
			return p, offset, nil
		}
	}
	return nil, 0, fmt.Errorf("%w: %s", domain.ErrGitObjectNotFound, id)
}

// Has reports whether the repository has an object.
func (v *View) Has(ctx context.Context, id OID) (bool, error) {
	_, _, err := v.find(ctx, id)
	if errors.Is(err, domain.ErrGitObjectNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Read returns an object, or domain.ErrGitObjectNotFound. It waits for memory, so a
// caller should close one object before it reads the next.
func (v *View) Read(ctx context.Context, id OID) (*Object, error) {
	p, offset, err := v.find(ctx, id)
	if err != nil {
		return nil, err
	}
	chain, err := p.chain(ctx, offset)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", id, err)
	}
	mem, err := v.e.acquire(ctx, chain.memory)
	if err != nil {
		return nil, err
	}
	o, err := p.object(ctx, id, chain, mem)
	if err != nil {
		mem.release()
		return nil, err
	}
	return o, nil
}

// readWith is Read with the memory of a request that has some already.
func (v *View) readWith(ctx context.Context, id OID, mem *lease) (*Object, error) {
	p, offset, err := v.find(ctx, id)
	if err != nil {
		return nil, err
	}
	chain, err := p.chain(ctx, offset)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", id, err)
	}
	if err := mem.grow(chain.memory); err != nil {
		return nil, err
	}
	o, err := p.object(ctx, id, chain, mem)
	if err != nil {
		mem.shrink(chain.memory)
	}
	return o, err
}

// A deltaChain is an object and the deltas that have to be applied to it.
type deltaChain struct {
	typ    Type
	parts  []chainPart // the last is no delta
	memory int64       // that making the object takes at most
	result int64       // size of the object
}

type chainPart struct{ data, size int64 }

// chain finds out what the object at an offset is made of. It reads hardly more than the
// headers, so that the memory is known before any is used.
func (p *pack) chain(ctx context.Context, offset int64) (*deltaChain, error) {
	c := &deltaChain{}
	var results []int64 // of the deltas, the last one first
	for {
		r := p.reader(ctx, offset)
		h, err := readEntryHeader(r)
		if err != nil {
			return nil, err
		}
		if err := p.e.checkInflated(h.size); err != nil {
			return nil, err
		}
		c.parts = append(c.parts, chainPart{data: r.offset, size: h.size})
		if h.typ.isObject() {
			c.typ, c.result = h.typ, h.size
			break
		}
		// A chain that is longer than the pack goes round in circles.
		if int64(len(c.parts)) >= p.idx.count {
			return nil, invalid("delta without a base")
		}
		if err := p.e.checkDepth(len(c.parts)); err != nil {
			return nil, err
		}
		result, err := deltaResultSize(r, h.size)
		if err != nil {
			return nil, err
		}
		if err := p.e.checkInflated(result); err != nil {
			return nil, err
		}
		results = append(results, result)
		if h.typ == ofsDelta {
			if h.back <= 0 || offset-h.back < packHeaderSize {
				return nil, invalid("delta without a base")
			}
			offset -= h.back
			continue
		}
		base, ok, err := p.idx.find(ctx, h.base)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, invalid("the base %s is not in the pack", h.base)
		}
		offset = base
	}
	c.memory = c.result
	for i := len(results) - 1; i >= 0; i-- {
		c.memory = max(c.memory, c.result+c.parts[i].size+results[i])
		c.result = results[i]
	}
	return c, nil
}

// deltaResultSize reads from a compressed delta how large the object will be.
func deltaResultSize(r io.Reader, size int64) (int64, error) {
	z, err := zlib.NewReader(r)
	if err != nil {
		return 0, inflateError(err)
	}
	head := make([]byte, min(size, maxDeltaSizes))
	if _, err := io.ReadFull(z, head); err != nil {
		return 0, inflateError(err)
	}
	_, result, _, err := deltaSizes(head)
	return result, err
}

// inflateError tells damaged data from a failure to read it.
func inflateError(err error) error {
	if errors.Is(err, zlib.ErrHeader) || errors.Is(err, zlib.ErrChecksum) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return invalid("damaged data: %v", err)
	}
	if isFlateError(err) {
		return invalid("damaged data: %v", err)
	}
	return err
}

// inflate returns the size bytes that are compressed at an offset.
func (f *file) inflate(ctx context.Context, offset, size int64) ([]byte, error) {
	z, err := zlib.NewReader(f.reader(ctx, offset))
	if err != nil {
		return nil, inflateError(err)
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(z, data); err != nil {
		return nil, inflateError(err)
	}
	// The checksum is only looked at after the end.
	if n, err := z.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		if err == nil || n != 0 {
			return nil, invalid("an object is longer than it says")
		}
		return nil, inflateError(err)
	}
	return data, nil
}

// object makes an object and checks that it is the one asked for. In the end, mem has
// only the memory for that, of what the chain needed.
func (p *pack) object(ctx context.Context, id OID, c *deltaChain, mem *lease) (*Object, error) {
	last := c.parts[len(c.parts)-1]
	data, err := p.inflate(ctx, last.data, last.size)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", id, err)
	}
	for i := len(c.parts) - 2; i >= 0; i-- {
		delta, err := p.inflate(ctx, c.parts[i].data, c.parts[i].size)
		if err == nil {
			data, err = applyDelta(data, delta)
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", id, err)
		}
	}
	if got, err := hashObject(c.typ, data); err != nil {
		return nil, fmt.Errorf("read %s: %w", id, err)
	} else if got != id {
		return nil, invalid("object %s has the ID %s", id, got)
	}
	mem.shrink(c.memory - int64(len(data)))
	return &Object{ID: id, Type: c.typ, Data: data, mem: mem}, nil
}

// stream reads an object that is no delta bit by bit. Its end is only reached if it is the
// object asked for.
func (p *pack) stream(ctx context.Context, id OID, c *deltaChain) (io.Reader, error) {
	z, err := zlib.NewReader(p.reader(ctx, c.parts[0].data))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", id, inflateError(err))
	}
	return &objectStream{z: z, id: id, left: c.result, sum: newObjectHash(c.typ, c.result)}, nil
}

type objectStream struct {
	z    io.Reader
	id   OID
	left int64
	sum  hash.Hash
}

func (s *objectStream) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	if s.left == 0 {
		// The checksum is only looked at after the end.
		if n, err := s.z.Read(b[:1]); n != 0 {
			return 0, invalid("object %s is longer than it says", s.id)
		} else if !errors.Is(err, io.EOF) {
			if err == nil {
				return 0, nil
			}
			return 0, fmt.Errorf("read %s: %w", s.id, inflateError(err))
		}
		if got, err := checkedSum(s.sum); err != nil || got != s.id {
			return 0, invalid("object %s has another content", s.id)
		}
		return 0, io.EOF
	}
	n, err := s.z.Read(b[:min(int64(len(b)), s.left)])
	s.left -= int64(n)
	s.sum.Write(b[:n])
	switch {
	case err == nil, s.left == 0 && errors.Is(err, io.EOF):
		return n, nil
	}
	return n, fmt.Errorf("read %s: %w", s.id, inflateError(err))
}
