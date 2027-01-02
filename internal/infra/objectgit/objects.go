package objectgit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/Work-Fort/Combine/internal/domain"
)

// What the lists that one call makes take in memory, with room for how they grow.
const (
	callMemory   = 64 << 10 // for every call
	nodeMemory   = 320      // for a commit
	changeMemory = 256      // for a changed file, without its path
	seenMemory   = 64       // for the ID of an object
	lineMemory   = 64       // for a line of a file, without its text
)

// largeFile is the size from which a file isn't compared line by line, but taken for a
// binary one, like Git does at another size.
const largeFile = 64 << 20

// Git knows these two without having them.
var (
	emptyTree = OID{0x4b, 0x82, 0x5d, 0xc6, 0x42, 0xcb, 0x6e, 0xb9, 0xa0, 0x60, 0xe5, 0x4b, 0xf8, 0xd6, 0x92, 0x88, 0xfb, 0xee, 0x49, 0x04}
	emptyBlob = OID{0xe6, 0x9d, 0xe2, 0x9b, 0xb2, 0xd1, 0xd6, 0x43, 0x4b, 0x8b, 0x29, 0xae, 0x77, 0x5a, 0xd8, 0xc2, 0xe4, 0x8c, 0x53, 0x91}
)

// objects reads Git objects during one call, and keeps what the call makes itself. All its
// memory is one lease, so a call never waits for memory while it holds some. What it can
// see doesn't change. It isn't safe for concurrent use.
type objects struct {
	ctx   context.Context // of the one call that it is made for
	view  *View
	mem   *lease
	nodes map[OID]*node
	// added has the objects that only this call knows, such as the tree of a merge.
	added map[OID]addedObject
}

type addedObject struct {
	typ  Type
	data []byte
}

func (v *View) objects(ctx context.Context) (*objects, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mem, err := v.e.acquire(ctx, callMemory)
	if err != nil {
		return nil, err
	}
	return &objects{ctx: ctx, view: v, mem: mem, nodes: map[OID]*node{}, added: map[OID]addedObject{}}, nil
}

// close gives all memory back.
func (o *objects) close() { o.mem.release() }

// add keeps an object and returns its ID.
func (o *objects) add(t Type, data []byte) (OID, error) {
	id, err := hashObject(t, data)
	if err != nil {
		return id, err
	}
	if _, ok := o.added[id]; ok {
		return id, nil
	}
	if err := o.mem.grow(int64(len(data)) + seenMemory); err != nil {
		return id, err
	}
	o.added[id] = addedObject{t, data}
	return id, nil
}

// builtin returns what needs no pack.
func (o *objects) builtin(id OID) (addedObject, bool) {
	switch id {
	case emptyTree:
		return addedObject{typ: Tree}, true
	case emptyBlob:
		return addedObject{typ: Blob}, true
	}
	a, ok := o.added[id]
	return a, ok
}

// any returns an object of any type. The caller gives its memory free with done.
func (o *objects) any(id OID) (Type, []byte, error) {
	if err := o.ctx.Err(); err != nil {
		return 0, nil, err
	}
	if a, ok := o.builtin(id); ok {
		return a.typ, a.data, o.mem.grow(int64(len(a.data)))
	}
	obj, err := o.view.readWith(o.ctx, id, o.mem)
	if err != nil {
		return 0, nil, err
	}
	return obj.Type, obj.Data, nil
}

func (o *objects) done(data []byte) { o.mem.shrink(int64(len(data))) }

// wrongType is an object that isn't what another one says it is.
type wrongType struct {
	id        OID
	got, want Type
}

func (e *wrongType) Error() string { return fmt.Sprintf("%s is a %s, not a %s", e.id, e.got, e.want) }

func (o *objects) read(id OID, want Type) ([]byte, error) {
	t, data, err := o.any(id)
	if err == nil && t != want {
		o.done(data)
		return nil, &wrongType{id, t, want}
	}
	return data, err
}

// stat returns the type and size of an object without reading all of it.
func (o *objects) stat(id OID) (Type, int64, error) {
	if err := o.ctx.Err(); err != nil {
		return 0, 0, err
	}
	if a, ok := o.builtin(id); ok {
		return a.typ, int64(len(a.data)), nil
	}
	p, offset, err := o.view.find(o.ctx, id)
	if err != nil {
		return 0, 0, err
	}
	c, err := p.chain(o.ctx, offset)
	if err != nil {
		return 0, 0, fmt.Errorf("look at %s: %w", id, err)
	}
	return c.typ, c.result, nil
}

func (o *objects) blobSize(id OID) (int64, error) {
	t, size, err := o.stat(id)
	if err == nil && t != Blob {
		err = &wrongType{id, t, Blob}
	}
	return size, err
}

// blobReader returns the content of a blob. One that isn't stored as a difference to another
// is read only as far as needed, and never as a whole into memory. The caller calls close.
func (o *objects) blobReader(id OID) (r io.Reader, size int64, closer func(), err error) {
	if size, err = o.blobSize(id); err != nil {
		return nil, 0, nil, err
	}
	if _, ok := o.builtin(id); !ok {
		p, offset, err := o.view.find(o.ctx, id)
		if err != nil {
			return nil, 0, nil, err
		}
		c, err := p.chain(o.ctx, offset)
		if err != nil {
			return nil, 0, nil, err
		}
		if len(c.parts) == 1 {
			r, err := p.stream(o.ctx, id, c)
			return r, size, func() {}, err
		}
	}
	data, err := o.read(id, Blob)
	if err != nil {
		return nil, 0, nil, err
	}
	return bytes.NewReader(data), size, func() { o.done(data) }, nil
}

// peel follows annotated tags to what they stand for.
func (o *objects) peel(id OID) (OID, Type, error) {
	for {
		t, _, err := o.stat(id)
		if err != nil || t != Tag {
			return id, t, err
		}
		data, err := o.read(id, Tag)
		if err != nil {
			return id, 0, err
		}
		err = links(Tag, data, func(to OID) error { id = to; return nil })
		o.done(data)
		if err != nil {
			return id, 0, err
		}
	}
}

// missing reports whether err means that there is no such object, or one of another type.
func missing(err error) bool {
	var wrong *wrongType
	return errors.Is(err, domain.ErrGitObjectNotFound) || errors.As(err, &wrong)
}
