package objectgit

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/objectstore"
)

func TestPackRoundTrip(t *testing.T) {
	f := newFixture(t, 12)
	all := f.objects(t, "main", "v1")
	for name, flags := range map[string][]string{
		"offset deltas": {"--delta-base-offset"},
		"ref deltas":    nil,
		"no deltas":     {"--window=0"},
	} {
		t.Run(name, func(t *testing.T) {
			pack := f.pack(t, "main\nv1", flags...)
			store := objectstore.NewMemory()
			e := testEngine(t, store, nil)
			p := publish(t, e, pack, options("p", nil, mustOID(t, f.commits[11])))
			if !bytes.Equal(content(t, store, p.PackKey), pack) {
				t.Error("a complete pack was changed")
			}
			if domain.IsPendingKey(p.PackKey) || domain.IsPendingKey(p.IdxKey) || !strings.HasPrefix(p.PackKey, "fort/git/7/1/") {
				t.Errorf("published at %s and %s", p.PackKey, p.IdxKey)
			}
			checkWithGit(t, store, p)
			store.ExpirePending()
			v := viewOf(t, e, p)
			checkObjects(t, v, f, all)
			if int64(len(all)) != p.ObjectCount {
				t.Errorf("%d objects; want %d", p.ObjectCount, len(all))
			}
			_, err := v.Read(t.Context(), OID{1})
			wantErr(t, err, domain.ErrGitObjectNotFound)
			if ok, err := v.Has(t.Context(), OID{1}); ok || err != nil {
				t.Errorf("Has = %v, %v", ok, err)
			}
		})
	}
}

// The stream can arrive in any pieces.
func TestReceiveInSmallPieces(t *testing.T) {
	f := newFixture(t, 3)
	store := objectstore.NewMemory()
	e := testEngine(t, store, nil)
	s, err := e.Receive(t.Context(), iotest.OneByteReader(bytes.NewReader(f.pack(t, "main", "--delta-base-offset"))), options("p", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := s.Promote(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	checkWithGit(t, store, *p)
}

func TestThinPack(t *testing.T) {
	f := newFixture(t, 12)
	old, tip := f.commits[5], f.commits[11]
	for name, flags := range map[string][]string{"offset deltas": {"--thin", "--delta-base-offset"}, "ref deltas": {"--thin"}} {
		t.Run(name, func(t *testing.T) {
			store := objectstore.NewMemory()
			e := testEngine(t, store, nil)
			first := publish(t, e, f.pack(t, old, "--delta-base-offset"), options("p1", nil))
			thin := f.pack(t, tip+"\n^"+old, flags...)
			second := publish(t, e, thin, options("p2", viewOf(t, e, first), mustOID(t, tip)))
			if second.Size <= int64(len(thin)) {
				t.Fatal("the pack wasn't thin")
			}
			store.ExpirePending()
			checkWithGit(t, store, second) // needs no other objects
			checkObjects(t, viewOf(t, e, second, first), f, f.objects(t, tip))

			// Without the base, and with that of another repository or generation.
			_, err := e.Receive(t.Context(), bytes.NewReader(thin), options("p3", nil))
			wantErr(t, err, domain.ErrGitPackIncomplete)
			for _, other := range []ReceiveOptions{{RepoID: 8, Generation: 1}, {RepoID: 7, Generation: 2}} {
				other.PushID, other.Base = "p4", viewOf(t, e, first)
				if _, err := e.Receive(t.Context(), bytes.NewReader(thin), other); err == nil {
					t.Error("used the objects of another repository")
				}
			}
			if _, err := e.View(8, 1, []domain.GitPack{first}); err == nil {
				t.Error("read the pack of another repository")
			}
		})
	}
}

// Objects can be in the pack and in the repository, and wait for each other in any order.
func TestThinPackOrder(t *testing.T) {
	a := blobID([]byte("a"))
	ab := blobID([]byte("ab"))
	abc := blobID([]byte("abc"))
	store := objectstore.NewMemory()
	e := testEngine(t, store, nil)
	base := viewOf(t, e, publish(t, e, rawPack(blob("a"), blob("ab")), options("base", nil)))

	onA := rawEntry{typ: refDelta, base: a, data: rawDelta(1, "b")}   // makes ab
	onAB := rawEntry{typ: refDelta, base: ab, data: rawDelta(2, "c")} // makes abc
	for i, pack := range [][]byte{rawPack(onA, onAB), rawPack(onAB, onA)} {
		p := publish(t, e, pack, options("p"+string(rune('0'+i)), base))
		if p.ObjectCount != 3 { // a is added, and ab isn't again
			t.Errorf("%d objects", p.ObjectCount)
		}
		checkWithGit(t, store, p)
		v := viewOf(t, e, p)
		for _, id := range []OID{a, ab, abc} {
			o, err := v.Read(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			o.Close()
		}
	}

	// ab comes from abc, which comes from ab of the repository: without that one, neither
	// can be read.
	back := binary.AppendUvarint(binary.AppendUvarint(nil, 3), 2)
	back = append(back, 0x80|0x10, 2)
	_, err := e.Receive(t.Context(), bytes.NewReader(rawPack(onAB, rawEntry{typ: refDelta, base: abc, data: back})), options("circle", base))
	wantErr(t, err, domain.ErrGitPackInvalid)
}

func TestConnectivity(t *testing.T) {
	f := newFixture(t, 4)
	store := objectstore.NewMemory()
	e := testEngine(t, store, nil)
	old, tip := f.commits[1], f.commits[3]
	// Everything that is new since old, without deltas for old objects.
	part := f.pack(t, tip+"\n^"+old)
	_, err := e.Receive(t.Context(), bytes.NewReader(part), options("p1", nil))
	wantErr(t, err, domain.ErrGitPackIncomplete)
	first := publish(t, e, f.pack(t, old), options("p2", nil))
	publish(t, e, part, options("p3", viewOf(t, e, first), mustOID(t, tip)))

	_, err = e.Receive(t.Context(), bytes.NewReader(part), options("p4", viewOf(t, e, first), OID{9}))
	wantErr(t, err, domain.ErrGitPackIncomplete)

	// A submodule names a commit that isn't here.
	submodule := rawEntry{typ: Tree, data: append([]byte("160000 sub\x00"), bytes.Repeat([]byte{5}, 20)...)}
	publish(t, e, rawPack(submodule), options("p5", nil))
	missing := rawEntry{typ: Tree, data: append([]byte("100644 file\x00"), bytes.Repeat([]byte{5}, 20)...)}
	_, err = e.Receive(t.Context(), bytes.NewReader(rawPack(missing)), options("p6", nil))
	wantErr(t, err, domain.ErrGitPackIncomplete)

	// A ref for a commit that exists comes with an empty pack.
	s, err := e.Receive(t.Context(), bytes.NewReader(rawPack()), options("p7", viewOf(t, e, first), mustOID(t, old)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Promote(t.Context()); s.Objects != 0 || err == nil {
		t.Errorf("empty pack: %d objects, %v", s.Objects, err)
	}
	_, err = e.Receive(t.Context(), bytes.NewReader(rawPack()), options("p8", viewOf(t, e, first), mustOID(t, tip)))
	wantErr(t, err, domain.ErrGitPackIncomplete)
}

// Ranges of different files must never be taken for each other, however similar they are.
func TestObjectCacheKeyIsolation(t *testing.T) {
	store := objectstore.NewMemory()
	e := testEngine(t, store, nil)
	one, two := publish(t, e, rawPack(blob("content 1")), options("p1", nil)), publish(t, e, rawPack(blob("content 2")), options("p2", nil))
	if one.Size != two.Size {
		t.Fatal("the packs must have the same layout")
	}
	for range 2 { // from the store, then from the cache
		for p, want := range map[*domain.GitPack]string{&one: "content 1", &two: "content 2"} {
			o, err := viewOf(t, e, *p).Read(t.Context(), blobID([]byte(want)))
			if err != nil {
				t.Fatal(err)
			}
			if string(o.Data) != want {
				t.Errorf("read %q; want %q", o.Data, want)
			}
			o.Close()
		}
	}

	c := newRangeCache(1000)
	key := rangeKey{fileID{"fort", 1, 1, "pack", packFile}, 0, 10}
	others := make([]rangeKey, 7)
	for i := range others {
		others[i] = key
	}
	others[0].fort = "other"
	others[1].repoID = 2
	others[2].generation = 2
	others[3].pack = "other"
	others[4].kind = idxFile
	others[5].start = 1
	others[6].end = 11
	c.add(key, []byte("x"))
	for _, other := range others {
		if _, ok := c.get(other); ok {
			t.Errorf("%+v is taken for %+v", key, other)
		}
	}
}

func TestCacheIsBounded(t *testing.T) {
	c := newRangeCache(100)
	key := func(i int64) rangeKey { return rangeKey{start: i} }
	for i := range int64(10) {
		c.add(key(i), make([]byte, 30))
		c.get(key(0)) // stays, because it is used
	}
	if _, ok := c.get(key(0)); !ok || c.size != 90 || len(c.ranges) != 3 || c.order.Len() != 3 {
		t.Errorf("%d bytes in %d ranges, first kept: %v", c.size, len(c.ranges), ok)
	}
	c.add(key(99), make([]byte, 101))
	if c.size != 90 {
		t.Error("kept a range that is larger than the cache")
	}
}

func TestPackBombs(t *testing.T) {
	zeros := rawEntry{typ: Blob, data: make([]byte, 1<<20)}
	deltas := []rawEntry{blob("a")}
	for i := range 10 {
		deltas = append(deltas, rawEntry{typ: ofsDelta, back: 1, data: rawDelta(1+i, "x")})
	}
	// A few bytes that copy the same 64 KiB a hundred times.
	many := binary.AppendUvarint(binary.AppendUvarint(nil, 1<<20), 100<<16)
	many = append(many, bytes.Repeat([]byte{0x80}, 100)...)
	copies := rawPack(zeros, rawEntry{typ: ofsDelta, back: 1, data: many})
	lie := rawPack(rawEntry{typ: Commit, data: []byte("x"), size: 1 << 50})

	for name, c := range map[string]struct {
		pack  []byte
		limit func(*Limits)
		want  error
	}{
		"inflated object":        {rawPack(zeros), func(l *Limits) { l.MaxInflatedBytes = 1<<20 - 1 }, domain.ErrGitLimit},
		"inflated sum":           {rawPack(zeros, blob("x")), func(l *Limits) { l.MaxInflatedBytes = 1 << 20 }, domain.ErrGitLimit},
		"inflated within":        {rawPack(zeros), func(l *Limits) { l.MaxInflatedBytes = 1 << 20 }, nil},
		"result of a delta":      {copies, func(l *Limits) { l.MaxInflatedBytes = 6 << 20 }, domain.ErrGitLimit},
		"result within":          {copies, func(l *Limits) { l.MaxInflatedBytes = 8 << 20 }, nil},
		"memory for a delta":     {copies, func(l *Limits) { l.MaxMemoryBytes, l.UploadBytes = 7<<20, 1 }, domain.ErrGitLimit},
		"objects":                {rawPack(blob("a"), blob("b"), blob("c")), func(l *Limits) { l.MaxObjects = 2 }, domain.ErrGitLimit},
		"objects within":         {rawPack(blob("a"), blob("b")), func(l *Limits) { l.MaxObjects = 2 }, nil},
		"number of objects":      {packHeader(1<<32 - 1), func(l *Limits) { l.MaxObjects = 0 }, domain.ErrGitLimit},
		"depth":                  {rawPack(deltas...), func(l *Limits) { l.MaxDeltaDepth = 9 }, domain.ErrGitLimit},
		"depth within":           {rawPack(deltas...), func(l *Limits) { l.MaxDeltaDepth = 10 }, nil},
		"length":                 {rawPack(blob("a")), func(l *Limits) { l.MaxPackBytes = 20 }, domain.ErrGitLimit},
		"size that is a lie":     {lie, nil, domain.ErrGitLimit},
		"lie without any limits": {lie, func(l *Limits) { l.MaxInflatedBytes, l.MaxMemoryBytes = 0, 0 }, domain.ErrGitPackInvalid},
		"no limits":              {copies, func(l *Limits) { *l = Limits{} }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			store := objectstore.NewMemory()
			e := testEngine(t, store, c.limit)
			s, err := e.Receive(t.Context(), bytes.NewReader(c.pack), options("p", nil))
			wantErr(t, err, c.want)
			if err == nil {
				s.Close()
			}
		})
	}
}

// Readers have limits of their own, for packs that were published with higher ones.
func TestReadLimits(t *testing.T) {
	entries := []rawEntry{blob("a")}
	for i := range 10 {
		entries = append(entries, rawEntry{typ: ofsDelta, back: 1, data: rawDelta(1+i, "x")})
	}
	store := objectstore.NewMemory()
	p := publish(t, testEngine(t, store, nil), rawPack(entries...), options("p", nil))
	last := blobID([]byte("axxxxxxxxxx"))
	for name, limit := range map[string]func(*Limits){
		"depth":    func(l *Limits) { l.MaxDeltaDepth = 9 },
		"inflated": func(l *Limits) { l.MaxInflatedBytes = 10 },
		"memory":   func(l *Limits) { l.MaxMemoryBytes = 20 },
	} {
		if _, err := viewOf(t, testEngine(t, store, limit), p).Read(t.Context(), last); !errors.Is(err, domain.ErrGitLimit) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMemoryAdmission(t *testing.T) {
	ctx := t.Context()
	store := objectstore.NewMemory()
	big := strings.Repeat("x", 1000)
	p := publish(t, testEngine(t, store, nil), rawPack(blob(big)), options("p", nil))
	id := blobID([]byte(big))
	e := testEngine(t, store, func(l *Limits) { l.MaxMemoryBytes = 2500 })
	v := viewOf(t, e, p)

	// Two fit, and the third waits until one is closed.
	one, err := v.Read(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	two, err := v.Read(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	done := make(chan error)
	go func() {
		_, err := v.Read(canceled, id)
		done <- err
	}()
	waitFor(t, e, 1)
	// A request that runs goes first, and doesn't wait.
	if err := one.mem.grow(400); err != nil {
		t.Error(err)
	}
	wantErr(t, one.mem.grow(400), domain.ErrGitBusy)
	wantErr(t, one.mem.grow(2000), domain.ErrGitLimit)
	cancel()
	wantErr(t, <-done, context.Canceled)
	go func() {
		o, err := v.Read(ctx, id)
		if err == nil {
			o.Close()
		}
		done <- err
	}()
	waitFor(t, e, 1)
	one.Close()
	if err := <-done; err != nil {
		t.Error(err)
	}
	two.Close()

	// Many at once never use more than there is.
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			o, err := v.Read(ctx, id)
			if err != nil {
				t.Error(err)
				return
			}
			o.Close()
		})
	}
	wg.Wait()
}

// waitFor returns once n requests wait for memory.
func waitFor(t *testing.T, e *Engine, n int) {
	t.Helper()
	for t.Context().Err() == nil {
		e.memory.mu.Lock()
		waiting := e.memory.waiting.Len()
		e.memory.mu.Unlock()
		if waiting == n {
			return
		}
	}
}

// No damage may go unnoticed or cause a panic.
func TestDamagedPacks(t *testing.T) {
	good := rawPack(blob("a"), rawEntry{typ: ofsDelta, back: 1, data: rawDelta(1, "b")}, rawEntry{typ: refDelta, base: blobID([]byte("ab")), data: rawDelta(2, "c")})
	e := testEngine(t, objectstore.NewMemory(), nil)
	receive := func(pack []byte) error {
		s, err := e.Receive(t.Context(), bytes.NewReader(pack), options("p", nil))
		if err == nil {
			s.Close()
		}
		return err
	}
	if err := receive(good); err != nil {
		t.Fatal(err)
	}
	known := func(err error) bool {
		return errors.Is(err, domain.ErrGitPackInvalid) || errors.Is(err, domain.ErrGitLimit) || errors.Is(err, domain.ErrGitPackIncomplete)
	}
	for i := range good {
		for _, bit := range []byte{1, 0x10, 0x80} {
			bad := slices.Clone(good)
			bad[i] ^= bit
			if err := receive(bad); !known(err) {
				t.Errorf("byte %d changed: %v", i, err)
			}
		}
		if err := receive(good[:i]); !known(err) {
			t.Errorf("only %d bytes: %v", i, err)
		}
	}
	for name, pack := range map[string][]byte{
		"more data":        append(slices.Clone(good), 0),
		"object twice":     rawPack(blob("a"), blob("a")),
		"delta of itself":  rawPack(blob("a"), rawEntry{typ: ofsDelta, data: rawDelta(1, "b")}),
		"copy from beyond": rawPack(blob("a"), rawEntry{typ: ofsDelta, back: 1, data: []byte{1, 2, 0x90, 2}}),
		"other base size":  rawPack(blob("a"), rawEntry{typ: ofsDelta, back: 1, data: rawDelta(2, "b")}),
		"empty delta":      rawPack(blob("a"), rawEntry{typ: ofsDelta, back: 1}),
		"reserved step":    rawPack(blob("a"), rawEntry{typ: ofsDelta, back: 1, data: []byte{1, 1, 0}}),
		"longer than said": rawPack(rawEntry{typ: Blob, data: []byte("abc"), size: 2}),
		"bad commit":       rawPack(rawEntry{typ: Commit, data: []byte("x")}),
		"bad tree":         rawPack(rawEntry{typ: Tree, data: []byte("100644 a\x00short")}),
		"bad tag":          rawPack(rawEntry{typ: Tag, data: []byte("object 12\n")}),
	} {
		if err := receive(pack); !errors.Is(err, domain.ErrGitPackInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A damaged file in the store gives an error, and never other content.
func TestDamagedStore(t *testing.T) {
	store := objectstore.NewMemory()
	p := publish(t, testEngine(t, store, nil), rawPack(blob("a"), rawEntry{typ: refDelta, base: blobID([]byte("a")), data: rawDelta(1, "b")}), options("p", nil))
	ids := map[string]OID{"a": blobID([]byte("a")), "ab": blobID([]byte("ab"))}
	for _, key := range []string{p.PackKey, p.IdxKey} {
		good := content(t, store, key)
		for i := range good {
			bad := slices.Clone(good)
			bad[i] ^= 0x81
			if _, err := store.PutObject(t.Context(), key, bytes.NewReader(bad), -1, domain.PutObjectOptions{}); err != nil {
				t.Fatal(err)
			}
			for want, id := range ids {
				o, err := viewOf(t, testEngine(t, store, nil), p).Read(t.Context(), id)
				if err == nil {
					if string(o.Data) != want {
						t.Errorf("%s byte %d: read %q; want %q", key, i, o.Data, want)
					}
					o.Close()
				}
			}
		}
		if _, err := store.PutObject(t.Context(), key, bytes.NewReader(good), -1, domain.PutObjectOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPromoteFaults(t *testing.T) {
	ctx := t.Context()
	pack := rawPack(blob("a"), blob("b"))
	staged := func(t *testing.T, store *objectstore.Memory) *Staged {
		t.Helper()
		s, err := testEngine(t, store, nil).Receive(ctx, bytes.NewReader(pack), options("p", nil))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	for _, op := range []objectstore.Op{objectstore.OpCopy, objectstore.OpPut} {
		t.Run("lost answer to "+string(op), func(t *testing.T) {
			store := objectstore.NewMemory()
			store.OnRequest = func(o objectstore.Op, key string) objectstore.Fault {
				if o == op && !domain.IsPendingKey(key) {
					return objectstore.Fault{Lost: domain.ErrObjectStoreUnavailable}
				}
				return objectstore.Fault{}
			}
			s := staged(t, store)
			for range 2 {
				p, err := s.Promote(ctx)
				if err != nil {
					t.Fatal(err)
				}
				checkWithGit(t, store, *p)
			}
		})
		t.Run("failed "+string(op), func(t *testing.T) {
			store := objectstore.NewMemory()
			var healthy atomic.Bool
			store.OnRequest = func(o objectstore.Op, key string) objectstore.Fault {
				if o == op && !domain.IsPendingKey(key) && !healthy.Load() {
					return objectstore.Fault{Before: domain.ErrObjectStoreUnavailable}
				}
				return objectstore.Fault{}
			}
			s := staged(t, store)
			_, err := s.Promote(ctx)
			wantErr(t, err, domain.ErrObjectStoreUnavailable)
			healthy.Store(true)
			if _, err := s.Promote(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("expired", func(t *testing.T) {
		store := objectstore.NewMemory()
		s := staged(t, store)
		store.ExpirePending()
		_, err := s.Promote(ctx)
		wantErr(t, err, domain.ErrObjectNotFound)
	})
	t.Run("replaced", func(t *testing.T) {
		store := objectstore.NewMemory()
		s := staged(t, store)
		if _, err := store.PutObject(ctx, s.key, strings.NewReader("other"), -1, domain.PutObjectOptions{}); err != nil {
			t.Fatal(err)
		}
		_, err := s.Promote(ctx)
		wantErr(t, err, domain.ErrObjectPrecondition)
	})
}

func TestReceiveFaults(t *testing.T) {
	store := objectstore.NewMemory()
	e := testEngine(t, store, nil)
	pack := rawPack(blob("a"), rawEntry{typ: ofsDelta, back: 1, data: rawDelta(1, "b")})
	broken := errors.New("connection reset")
	_, err := e.Receive(t.Context(), io.MultiReader(bytes.NewReader(pack[:20]), iotest.ErrReader(broken)), options("p", nil))
	wantErr(t, err, broken)
	if err := store.ListPrefix(t.Context(), "", func(o domain.ObjectInfo) error { return errors.New(o.Key) }); err != nil {
		t.Errorf("a broken push left %v", err)
	}

	// Reads are repeated, and a failed upload stops the push.
	failures := 2
	store.OnRequest = func(op objectstore.Op, _ string) objectstore.Fault {
		if op == objectstore.OpGet && failures > 0 {
			failures--
			return objectstore.Fault{Before: domain.ErrObjectStoreUnavailable}
		}
		return objectstore.Fault{}
	}
	publish(t, e, pack, options("p", nil))
	store.OnRequest = func(op objectstore.Op, _ string) objectstore.Fault {
		if op == objectstore.OpPut {
			return objectstore.Fault{Before: domain.ErrObjectStoreUnavailable}
		}
		return objectstore.Fault{}
	}
	_, err = e.Receive(t.Context(), bytes.NewReader(pack), options("q", nil))
	wantErr(t, err, domain.ErrObjectStoreUnavailable)
	store.OnRequest = nil

	for _, id := range []string{"", ".", "..", "a/b"} {
		if _, err := e.Receive(t.Context(), bytes.NewReader(pack), options(id, nil)); err == nil {
			t.Errorf("accepted the push ID %q", id)
		}
	}
	if _, err := New(store, domain.NoQuota{}, "fort/pending", Limits{}); err == nil {
		t.Error("accepted a prefix that expires")
	}
}

func TestReceiveQuota(t *testing.T) {
	f := newFixture(t, 12)
	store := objectstore.NewMemory()
	old, tip := f.commits[5], f.commits[11]
	first := f.pack(t, old)
	thin := f.pack(t, tip+"\n^"+old, "--thin")
	e := testEngine(t, store, nil)
	p1 := publish(t, e, first, options("p1", nil))
	p2 := publish(t, e, thin, options("p2", viewOf(t, e, p1)))
	need := p2.Size + int64(len(content(t, store, p2.IdxKey)))

	for _, c := range []struct {
		limit int64
		want  error
	}{{need, nil}, {need - 1, domain.ErrQuotaExceeded}, {int64(len(thin)) - 1, domain.ErrQuotaExceeded}} {
		quota := objectstore.NewQuota(c.limit)
		e := testEngine(t, store, nil)
		e.quota = quota
		s, err := e.Receive(t.Context(), bytes.NewReader(thin), options("p3", viewOf(t, e, p1)))
		wantErr(t, err, c.want)
		if err == nil {
			if _, reserved := quota.Usage(); reserved != need {
				t.Errorf("reserved %d; want %d", reserved, need)
			}
			s.Close()
		}
	}
}

func TestPackWriter(t *testing.T) {
	var b bytes.Buffer
	w, err := NewPackWriter(&b, 2)
	if err != nil {
		t.Fatal(err)
	}
	id, err := w.WriteObject(Blob, 3, strings.NewReader("abc"))
	if err != nil || id.String() != "f2ba8f84ab5c1bce84a7b441cb1959cfc7093b7f" {
		t.Errorf("object = %s, %v", id, err)
	}
	if _, err := w.Close(); err == nil {
		t.Error("closed with an object missing")
	}
	if _, err := w.WriteObject(Tree, 0, strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteObject(Blob, 0, strings.NewReader("")); err == nil {
		t.Error("wrote more objects than announced")
	}
	sum, err := w.Close()
	if err != nil {
		t.Fatal(err)
	}
	store := objectstore.NewMemory()
	p := publish(t, testEngine(t, store, nil), b.Bytes(), options("p", nil))
	checkWithGit(t, store, p)
	if !bytes.Equal(w.Index(sum), content(t, store, p.IdxKey)) {
		t.Error("the index differs")
	}

	if w, err = NewPackWriter(io.Discard, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteObject(Blob, 3, strings.NewReader("ab")); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("short object: %v", err)
	}
	if _, err := w.Close(); err == nil {
		t.Error("closed a damaged pack")
	}
}

// A push that reuses an ID must not see what the other one left in the cache.
func TestReusedPushID(t *testing.T) {
	store := objectstore.NewMemory()
	e := testEngine(t, store, nil)
	for _, base := range []string{"a", "b"} {
		p := publish(t, e, rawPack(blob(base), rawEntry{typ: ofsDelta, back: 1, data: rawDelta(1, "x")}), options("p", nil))
		checkWithGit(t, store, p)
	}
}

// Packs over 2 GiB have offsets that take a second table.
func TestLargeOffsets(t *testing.T) {
	entries := []indexEntry{{oid: OID{0}, offset: 12}, {oid: OID{0xff}, offset: 1 << 40}, {oid: OID{7}, offset: idxLarge - 1}, {oid: OID{7, 1}, offset: idxLarge}}
	want := slices.Clone(entries)
	data := buildIndex(entries, [20]byte{})
	if int64(len(data)) != indexSize(want) {
		t.Errorf("%d bytes; want %d", len(data), indexSize(want))
	}
	store := objectstore.NewMemory()
	if _, err := store.PutObject(t.Context(), "idx", bytes.NewReader(data), -1, domain.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	x := index{file{e: testEngine(t, store, nil), key: "idx"}, int64(len(want))}
	for _, e := range want {
		if got, ok, err := x.find(t.Context(), e.oid); got != e.offset || !ok || err != nil {
			t.Errorf("offset = %d, %v, %v; want %d", got, ok, err, e.offset)
		}
	}
	if _, ok, err := x.find(t.Context(), OID{7, 0, 1}); ok || err != nil {
		t.Errorf("found an object that isn't there, %v", err)
	}
}

// Nothing may be written to a disk, not even for a moment.
func TestZeroWritableDisk(t *testing.T) {
	f := newFixture(t, 12)
	old, tip := f.commits[5], f.commits[11]
	first, thin, ids := f.pack(t, old, "--delta-base-offset"), f.pack(t, tip+"\n^"+old, "--thin"), f.objects(t, tip)
	t.Setenv("TMPDIR", "/nonexistent")
	t.Chdir("/proc/self") // where nobody can create a file

	store := objectstore.NewMemory()
	e := testEngine(t, store, nil)
	p1 := publish(t, e, first, options("p1", nil))
	p2 := publish(t, e, thin, options("p2", viewOf(t, e, p1)))
	for _, id := range ids {
		o, err := viewOf(t, e, p2, p1).Read(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		o.Close()
	}
}

func wantErr(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Errorf("got %v; want %v", got, want)
	}
}
