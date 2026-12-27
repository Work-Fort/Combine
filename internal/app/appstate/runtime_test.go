package appstate_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func grantFor(user string, s *combinev1.AppStateSlot) *combinev1.AppStateGrant {
	return &combinev1.AppStateGrant{
		UserId: user, SlotId: s.GetId(), Host: "app-1.example",
		Build: proto.Clone(s.GetBuild()).(*combinev1.AppStateBuild),
	}
}

// index declares files given as path, content pairs.
func index(pairs ...string) []*combinev1.AppStateFile {
	var out []*combinev1.AppStateFile
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, &combinev1.AppStateFile{Path: pairs[i], Sha256: sum(pairs[i+1]), Size: int64(len(pairs[i+1]))})
	}
	return out
}

func encode(m proto.Message) string {
	b, err := wire.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// runtime calls the runtime API as the gateway. A nil grant sends no header.
func (e *env) runtime(method, path string, grant *combinev1.AppStateGrant, body io.Reader, extra header) *httptest.ResponseRecorder {
	e.Helper()
	r := httptest.NewRequestWithContext(e.Context(), method, "/combine/v1/app-state/runtime/"+path, body)
	r.Header.Set("Test-Service", "gateway")
	r.Header.Set("Content-Type", "application/json")
	if grant != nil {
		r.Header.Set(grantHeader, base64.RawURLEncoding.EncodeToString([]byte(encode(grant))))
	}
	for k, v := range extra {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

// want checks the status, and the code of a refusal or the type of a success.
func (e *env) want(w *httptest.ResponseRecorder, status int, code string, into proto.Message) {
	e.Helper()
	if code != "" {
		into = &combinev1.AppStateError{}
	}
	err := wire.Unmarshal(w.Body.Bytes(), into)
	if se, ok := into.(*combinev1.AppStateError); err != nil || w.Code != status || ok && se.GetCode() != code {
		e.Fatalf("got %d %s (%v), want %d %s", w.Code, w.Body, err, status, code)
	}
}

func beginBody(g *combinev1.AppStateGrant, revision int64, key string, files []*combinev1.AppStateFile) io.Reader {
	return strings.NewReader(encode(&combinev1.BeginAppStateWriteRequest{
		Grant: g, ExpectedRevision: &revision, IdempotencyKey: key, Files: files,
	}))
}

func (e *env) begin(g *combinev1.AppStateGrant, revision int64, key string, files []*combinev1.AppStateFile) *combinev1.BeginAppStateWriteResponse {
	e.Helper()
	var resp combinev1.BeginAppStateWriteResponse
	e.want(e.runtime("POST", "writes", nil, beginBody(g, revision, key, files), nil), http.StatusOK, "", &resp)
	return &resp
}

func (e *env) put(g *combinev1.AppStateGrant, write, content string) {
	e.Helper()
	var resp combinev1.UploadAppStateFileResponse
	e.want(e.runtime("PUT", "writes/"+write+"/files/"+sum(content), g, strings.NewReader(content), nil), http.StatusOK, "", &resp)
	if resp.GetSha256() != sum(content) || resp.GetSize() != int64(len(content)) {
		e.Errorf("upload = %v", &resp)
	}
}

func (e *env) complete(g *combinev1.AppStateGrant, write string) *httptest.ResponseRecorder {
	e.Helper()
	return e.runtime("POST", "writes/"+write+"/complete", nil, strings.NewReader(encode(&combinev1.CompleteAppStateWriteRequest{Grant: g})), nil)
}

// save does a whole write.
func (e *env) save(g *combinev1.AppStateGrant, revision int64, key string, pairs ...string) *combinev1.AppStateSnapshot {
	e.Helper()
	begun := e.begin(g, revision, key, index(pairs...))
	for i := 1; i < len(pairs); i += 2 {
		if slices.Contains(begun.GetMissingSha256(), sum(pairs[i])) {
			e.put(g, begun.GetWriteId(), pairs[i])
		}
	}
	var resp combinev1.CompleteAppStateWriteResponse
	e.want(e.complete(g, begun.GetWriteId()), http.StatusOK, "", &resp)
	return resp.GetSnapshot()
}

func (e *env) load(g *combinev1.AppStateGrant) *combinev1.AppStateSnapshot {
	e.Helper()
	var resp combinev1.LoadAppStateResponse
	e.want(e.runtime("POST", "load", nil, strings.NewReader(encode(&combinev1.LoadAppStateRequest{Grant: g})), nil), http.StatusOK, "", &resp)
	return resp.GetSnapshot()
}

// conflict checks the answer to a stale write.
func (e *env) conflict(w *httptest.ResponseRecorder) *combinev1.AppStateConflict {
	e.Helper()
	var se combinev1.AppStateError
	if err := wire.Unmarshal(w.Body.Bytes(), &se); err != nil || w.Code != http.StatusConflict ||
		se.GetCode() != appstate.CodeStaleRevision || se.GetConflict().GetSnapshotId() == "" {
		e.Fatalf("got %d %s (%v), want a conflict", w.Code, w.Body, err)
	}
	return se.GetConflict()
}

// hasConflicts checks what the user sees of a slot's conflicts.
func (e *env) hasConflicts(g *combinev1.AppStateGrant, want int32) {
	e.Helper()
	for query, listed := range map[string]bool{"": true, "?conflicts_only=true": want > 0} {
		var resp combinev1.ListAppStateSlotsResponse
		e.ok(g.GetUserId(), "GET", "slots"+query, "", &resp)
		i := slices.IndexFunc(resp.GetSlots(), func(s *combinev1.AppStateSlot) bool { return s.GetId() == g.GetSlotId() })
		if (i >= 0) != listed || listed && resp.GetSlots()[i].GetConflictCount() != want {
			e.Errorf("slots%s = %v, want %d conflicts", query, resp.GetSlots(), want)
		}
	}
}

// stored counts the contents on disk, and checks that no transfer left a file.
func (e *env) stored(want int) {
	e.Helper()
	got := 0
	err := filepath.WalkDir(e.dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && path != filepath.Join(e.dir, recordsFile) {
			got++
			if strings.Contains(path, incompleteDir) {
				e.Errorf("left over: %s", path)
			}
		}
		return err
	})
	if err != nil || got != want {
		e.Errorf("%d files on disk (%v), want %d", got, err, want)
	}
}

func TestSaveAndLoad(t *testing.T) {
	onStores(t, func(e *env) {
		slot := e.create("ann", "prj_1", "app1", buildA, "one")
		g := grantFor("ann", slot)
		if snap := e.load(g); snap != nil {
			e.Errorf("empty slot = %v", snap)
		}

		begun := e.begin(g, 0, "k1", index("z.txt", "zed", "Ä/b.txt", "bee", "copy", "zed", "empty", ""))
		if len(begun.GetMissingSha256()) != 3 || begun.GetWriteId() == "" || begun.GetExpiresAt() == nil {
			e.Fatalf("begin = %v", begun)
		}
		first := e.save(g, 0, "k1", "z.txt", "zed", "Ä/b.txt", "bee", "copy", "zed", "empty", "")
		var paths []string
		for _, f := range first.GetFiles() {
			paths = append(paths, f.GetPath())
		}
		if first.GetRevision() != 1 || first.GetBaseRevision() != 0 || first.GetSlotId() != slot.GetId() || first.GetConflict() ||
			!slices.Equal(paths, []string{"copy", "empty", "z.txt", "Ä/b.txt"}) {
			e.Errorf("first = %v", first)
		}
		if got := e.load(g); !proto.Equal(got, first) {
			e.Errorf("load = %v, want %v", got, first)
		}
		e.stored(3)

		// Only what changed is sent.
		begun = e.begin(g, 1, "k2", index("z.txt", "zed", "Ä/b.txt", "new"))
		if !slices.Equal(begun.GetMissingSha256(), []string{sum("new")}) {
			e.Errorf("missing = %v", begun.GetMissingSha256())
		}
		second := e.save(g, 1, "k2", "z.txt", "zed", "Ä/b.txt", "new")
		if got := e.load(g); got.GetRevision() != 2 || got.GetBaseRevision() != 1 || !proto.Equal(got, second) {
			e.Errorf("load = %v, want %v", got, second)
		}

		for content, snap := range map[string]*combinev1.AppStateSnapshot{"zed": second, "new": second, "bee": first, "": first} {
			w := e.runtime("GET", "snapshots/"+snap.GetId()+"/files/"+sum(content), g, nil, nil)
			if w.Code != http.StatusOK || w.Body.String() != content || w.Header().Get("Content-Length") != fmt.Sprint(len(content)) {
				e.Errorf("file %q = %d %q %v", content, w.Code, w.Body, w.Header())
			}
		}
		e.want(e.runtime("GET", "snapshots/"+second.GetId()+"/files/"+sum("bee"), g, nil, nil), http.StatusNotFound, "not_found", nil)

		var slots combinev1.ListAppStateSlotsResponse
		e.ok("ann", "GET", "slots", "", &slots)
		if s := slots.GetSlots()[0]; s.GetCurrentRevision() != 2 || !s.GetUpdatedAt().AsTime().After(slot.GetUpdatedAt().AsTime()) {
			e.Errorf("slot = %v", s)
		}

		// A snapshot without files is not an empty slot.
		e.save(g, 2, "k3")
		if got := e.load(g); got.GetRevision() != 3 || len(got.GetFiles()) != 0 {
			e.Errorf("load = %v", got)
		}
	})
}

// Every call checks the user, slot, build and access, and answers like for a slot
// that does not exist.
func TestGrant(t *testing.T) {
	onStores(t, func(e *env) {
		slot := e.create("ann", "prj_1", "app1", buildA, "one")
		other := grantFor("ann", e.create("ann", "prj_1", "app1", buildA, "two"))
		bobs := grantFor("bob", e.create("bob", "prj_1", "app1", buildA, "bob's"))
		good := grantFor("ann", slot)
		snap := e.save(good, 0, "k", "a", "one")
		open := e.begin(good, 1, "open", index("a", "two"))

		var missing string
		refusedAll := func(name string, g *combinev1.AppStateGrant) {
			e.Helper()
			for call, w := range map[string]*httptest.ResponseRecorder{
				"load":     e.runtime("POST", "load", nil, strings.NewReader(encode(&combinev1.LoadAppStateRequest{Grant: g})), nil),
				"file":     e.runtime("GET", "snapshots/"+snap.GetId()+"/files/"+sum("one"), g, nil, nil),
				"upload":   e.runtime("PUT", "writes/"+open.GetWriteId()+"/files/"+sum("two"), g, strings.NewReader("two"), nil),
				"complete": e.complete(g, open.GetWriteId()),
			} {
				// The other slots exist, so loading them works.
				if call == "load" && (g == other || g == bobs) {
					continue
				}
				if missing == "" {
					missing = w.Body.String()
				}
				if w.Code != http.StatusNotFound || w.Body.String() != missing {
					e.Errorf("%s: %s = %d %s", name, call, w.Code, w.Body)
				}
			}
		}
		change := func(fn func(*combinev1.AppStateGrant)) *combinev1.AppStateGrant {
			g := proto.Clone(good).(*combinev1.AppStateGrant)
			fn(g)
			return g
		}
		refusedAll("no such slot", change(func(g *combinev1.AppStateGrant) { g.SlotId = "none" }))
		refusedAll("another slot of the user", other)
		refusedAll("another user's slot", bobs)
		for name, g := range map[string]*combinev1.AppStateGrant{
			"another user":    change(func(g *combinev1.AppStateGrant) { g.UserId = "bob" }),
			"no user":         change(func(g *combinev1.AppStateGrant) { g.UserId = "" }),
			"zero byte":       change(func(g *combinev1.AppStateGrant) { g.SlotId = "\x00" }),
			"another project": change(func(g *combinev1.AppStateGrant) { g.Build.ProjectId = "prj_2" }),
			"another app":     change(func(g *combinev1.AppStateGrant) { g.Build.AppId = "app2" }),
			"another build":   change(func(g *combinev1.AppStateGrant) { g.Build.BundleDigest = buildB }),
			"no build":        change(func(g *combinev1.AppStateGrant) { g.Build = nil }),
		} {
			refusedAll(name, g)
			e.want(e.runtime("POST", "writes", nil, beginBody(g, 1, "x", nil), nil), http.StatusNotFound, "not_found", nil)
		}

		delete(e.rights["ann"], "prj_1")
		refusedAll("no access any more", good)
		e.rights["ann"]["prj_1"] = true

		// Nothing of this changed the slot, and the write can go on.
		if got := e.load(good); !proto.Equal(got, snap) {
			e.Errorf("load = %v, want %v", got, snap)
		}
		e.put(good, open.GetWriteId(), "two")
		e.want(e.complete(good, open.GetWriteId()), http.StatusOK, "", &combinev1.CompleteAppStateWriteResponse{})
	})
}

// Only the gateway may call, and only the host of the grant may write.
func TestRuntimeCallers(t *testing.T) {
	onStores(t, func(e *env) {
		g := grantFor("ann", e.create("ann", "prj_1", "app1", buildA, "one"))
		for _, c := range [][2]string{
			{"POST", "load"},
			{"GET", "snapshots/x/files/" + buildA},
			{"POST", "writes"},
			{"PUT", "writes/x/files/" + buildA},
			{"POST", "writes/x/complete"},
		} {
			e.want(e.runtime(c[0], c[1], g, strings.NewReader("{}"), header{"Test-Service": "", "Test-User": "ann"}), http.StatusForbidden, "forbidden", nil)
		}
		for origin, want := range map[string]int{
			"https://app-1.example": 200, "http://app-1.example:8080": 200,
			"https://app-2.example": 403, "https://example": 403, "null": 403, "": 403,
		} {
			if w := e.runtime("POST", "writes", nil, beginBody(g, 0, "k", nil), header{"Origin": origin}); w.Code != want {
				e.Errorf("origin %q = %d %s, want %d", origin, w.Code, w.Body, want)
			}
		}
		for _, host := range []string{"", "https://app-1.example", "app-1.example:80", "a b"} {
			bad := proto.Clone(g).(*combinev1.AppStateGrant)
			bad.Host = host
			e.want(e.runtime("POST", "writes", nil, beginBody(bad, 0, "k", nil), nil), http.StatusBadRequest, "invalid_request", nil)
		}
		e.want(e.runtime("POST", "load", nil, strings.NewReader("{}"), nil), http.StatusBadRequest, "invalid_request", nil)
		e.want(e.runtime("GET", "snapshots/x/files/"+buildA, nil, nil, nil), http.StatusBadRequest, "invalid_request", nil)
		e.want(e.runtime("GET", "snapshots/x/files/"+buildA, nil, nil, header{grantHeader: "?"}), http.StatusBadRequest, "invalid_request", nil)
	})
}

// A write that breaks off or sends wrong bytes leaves the last snapshot as it is.
func TestBrokenUpload(t *testing.T) {
	onStores(t, func(e *env) {
		g := grantFor("ann", e.create("ann", "prj_1", "app1", buildA, "one"))
		good := e.save(g, 0, "k1", "a", "good")
		begun := e.begin(g, 1, "k2", index("a", "better", "b", "more"))
		path := "writes/" + begun.GetWriteId() + "/files/"

		for name, body := range map[string]io.Reader{
			"wrong bytes": strings.NewReader("bitter"),
			"too short":   io.MultiReader(strings.NewReader("bet")),
			"too long":    io.MultiReader(strings.NewReader("better!")),
			"wrong size":  strings.NewReader("better!"),
			"cut off":     io.MultiReader(strings.NewReader("bet"), brokenReader{}),
		} {
			w := e.runtime("PUT", path+sum("better"), g, body, nil)
			if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), appstate.CodeHashMismatch) {
				e.Errorf("%s = %d %s", name, w.Code, w.Body)
			}
		}
		e.want(e.runtime("PUT", path+sum("other"), g, strings.NewReader("other"), nil), http.StatusNotFound, "not_found", nil)
		e.want(e.runtime("PUT", path+"x", g, strings.NewReader("other"), nil), http.StatusNotFound, "not_found", nil)
		e.stored(1)

		e.put(g, begun.GetWriteId(), "better")
		e.want(e.complete(g, begun.GetWriteId()), http.StatusConflict, "missing_files", nil)
		if got := e.load(g); !proto.Equal(got, good) {
			e.Errorf("load = %v, want %v", got, good)
		}

		// The same request goes on where it stopped.
		again := e.begin(g, 1, "k2", index("b", "more", "a", "better"))
		if again.GetWriteId() != begun.GetWriteId() || !slices.Equal(again.GetMissingSha256(), []string{sum("more")}) {
			e.Errorf("resumed = %v", again)
		}
		e.put(g, begun.GetWriteId(), "better")
		e.put(g, begun.GetWriteId(), "more")
		e.want(e.complete(g, begun.GetWriteId()), http.StatusOK, "", &combinev1.CompleteAppStateWriteResponse{})
	})
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestRetries(t *testing.T) {
	onStores(t, func(e *env) {
		slot := e.create("ann", "prj_1", "app1", buildA, "one")
		g := grantFor("ann", slot)
		first := e.save(g, 0, "k1", "a", "one")
		e.save(g, 1, "k2", "a", "two")

		again := e.begin(g, 0, "k1", index("a", "one"))
		if !proto.Equal(again.GetSnapshot(), first) || again.GetWriteId() != "" || len(again.GetMissingSha256()) != 0 {
			e.Errorf("retry = %v, want %v", again, first)
		}
		if got := e.load(g).GetRevision(); got != 2 {
			e.Errorf("revision after a retry = %d, want 2", got)
		}

		e.want(e.runtime("POST", "writes", nil, beginBody(g, 0, "k1", index("a", "x")), nil), http.StatusConflict, "key_reused", nil)
		e.want(e.runtime("POST", "writes", nil, beginBody(g, 1, "k1", index("a", "one")), nil), http.StatusConflict, "key_reused", nil)
		two := grantFor("ann", e.create("ann", "prj_1", "app1", buildA, "two"))
		e.want(e.runtime("POST", "writes", nil, beginBody(two, 0, "k1", index("a", "one")), nil), http.StatusConflict, "key_reused", nil)
		// Another user's key is separate.
		e.save(grantFor("bob", e.create("bob", "prj_1", "app1", buildA, "bob's")), 0, "k1", "a", "x")

		// Completing again, also at the same time, gives the same answer.
		begun := e.begin(g, 2, "k3", index("a", "one"))
		answers := make([]string, 8)
		var wg sync.WaitGroup
		for i := range answers {
			wg.Go(func() {
				w := e.complete(g, begun.GetWriteId())
				answers[i] = fmt.Sprint(w.Code, w.Body)
			})
		}
		wg.Wait()
		if len(slices.Compact(answers)) != 1 || !strings.HasPrefix(answers[0], "200") {
			e.Errorf("answers = %q", answers)
		}
		if got := e.load(g).GetRevision(); got != 3 {
			e.Errorf("revision = %d, want 3", got)
		}
	})
}

// Two devices went on from the same snapshot.
func TestStaleWrite(t *testing.T) {
	onStores(t, func(e *env) {
		g := grantFor("ann", e.create("ann", "prj_1", "app1", buildA, "one"))
		e.save(g, 0, "k", "a", "start")
		one := e.begin(g, 1, "one", index("a", "from one"))
		two := e.begin(g, 1, "two", index("a", "from two"))
		e.put(g, one.GetWriteId(), "from one")
		e.put(g, two.GetWriteId(), "from two")
		won := &combinev1.CompleteAppStateWriteResponse{}
		e.want(e.complete(g, two.GetWriteId()), http.StatusOK, "", won)
		kept := ""
		for range 2 {
			for _, w := range []*httptest.ResponseRecorder{
				e.complete(g, one.GetWriteId()),
				e.runtime("POST", "writes", nil, beginBody(g, 1, "one", index("a", "from one")), nil),
			} {
				c := e.conflict(w)
				if c.GetCurrentRevision() != 2 || kept != "" && c.GetSnapshotId() != kept {
					e.Errorf("conflict = %v, want snapshot %q at revision 2", c, kept)
				}
				kept = c.GetSnapshotId()
			}
		}
		if got := e.load(g); got.GetRevision() != 2 || !proto.Equal(got, won.GetSnapshot()) {
			e.Errorf("load = %v, want %v", got, won.GetSnapshot())
		}
		e.stored(3)
		e.hasConflicts(g, 1)

		// The app cannot load the conflict, and going on from the old snapshot
		// makes another one. The retries above are still answered alike.
		e.want(e.runtime("GET", "snapshots/"+kept+"/files/"+sum("from one"), g, nil, nil), http.StatusNotFound, "not_found", nil)
		later := e.begin(g, 1, "later", index("a", "from one, later"))
		e.put(g, later.GetWriteId(), "from one, later")
		if c := e.conflict(e.complete(g, later.GetWriteId())); c.GetSnapshotId() == kept || c.GetCurrentRevision() != 2 {
			e.Errorf("second conflict = %v", c)
		}
		e.save(g, 2, "on", "a", "from two, later")
		if c := e.conflict(e.complete(g, one.GetWriteId())); c.GetSnapshotId() != kept || c.GetCurrentRevision() != 2 {
			e.Errorf("late retry = %v", c)
		}
		snap, err := e.store.SnapshotByID(e.Context(), kept)
		if err != nil {
			e.Fatal(err)
		}
		if p := snap.Proto(); !p.GetConflict() || p.GetRevision() != 0 || p.GetBaseRevision() != 1 || p.GetFiles()[0].GetSha256() != sum("from one") {
			e.Errorf("kept = %v", p)
		}

		// A revision that is not there yet is no better.
		ahead := e.begin(g, 9, "ahead", nil)
		e.conflict(e.complete(g, ahead.GetWriteId()))
		e.hasConflicts(g, 3)
	})
}

// Several devices write at the same moment: one wins, and nothing is lost.
func TestStaleWriteConcurrent(t *testing.T) {
	onStores(t, func(e *env) {
		g := grantFor("ann", e.create("ann", "prj_1", "app1", buildA, "one"))
		codes := make([]int, 8)
		var wg sync.WaitGroup
		for i := range codes {
			wg.Go(func() {
				content := fmt.Sprint("content ", i)
				var begun combinev1.BeginAppStateWriteResponse
				w := e.runtime("POST", "writes", nil, beginBody(g, 0, content, index("a", content)), nil)
				if err := wire.Unmarshal(w.Body.Bytes(), &begun); err != nil || w.Code != http.StatusOK {
					e.Errorf("begin = %d %s", w.Code, w.Body)
					return
				}
				e.put(g, begun.GetWriteId(), content)
				codes[i] = e.complete(g, begun.GetWriteId()).Code
			})
		}
		wg.Wait()
		slices.Sort(codes)
		if codes[0] != http.StatusOK || codes[1] != http.StatusConflict || codes[7] != http.StatusConflict {
			e.Errorf("codes = %v, want one 200", codes)
		}
		if got := e.load(g).GetRevision(); got != 1 {
			e.Errorf("revision = %d, want 1", got)
		}
		e.stored(8)
		e.hasConflicts(g, 7)
	})
}

// Nothing tells whether the user, or someone else, has a file elsewhere.
func TestContentsArePrivate(t *testing.T) {
	onStores(t, func(e *env) {
		e.save(grantFor("ann", e.create("ann", "prj_1", "app1", buildA, "one")), 0, "k", "a", "same")
		for _, g := range []*combinev1.AppStateGrant{
			grantFor("ann", e.create("ann", "prj_1", "app1", buildA, "two")),
			grantFor("bob", e.create("bob", "prj_1", "app1", buildA, "bob's")),
		} {
			begun := e.begin(g, 0, "p", index("a", "same"))
			if !slices.Equal(begun.GetMissingSha256(), []string{sum("same")}) {
				e.Errorf("%s: missing = %v", g.GetUserId(), begun.GetMissingSha256())
			}
			e.want(e.runtime("PUT", "writes/"+begun.GetWriteId()+"/files/"+sum("same"), g, strings.NewReader("lie!"), nil), http.StatusUnprocessableEntity, "hash_mismatch", nil)
			e.save(g, 0, "p", "a", "same")
		}
		e.stored(2) // one for each user
	})
}

func TestDeleteSlotDeletesFiles(t *testing.T) {
	onStores(t, func(e *env) {
		one, two := e.create("ann", "prj_1", "app1", buildA, "one"), e.create("ann", "prj_1", "app1", buildA, "two")
		g := grantFor("ann", one)
		e.save(g, 0, "k1", "a", "both", "b", "only one")
		e.save(grantFor("ann", two), 0, "k2", "a", "both")
		open := e.begin(g, 1, "open", index("c", "late", "d", "later"))
		e.put(g, open.GetWriteId(), "late")
		e.stored(3)

		// The slot is deleted while the last file is on its way.
		body := readerFunc(func() { e.ok("ann", "DELETE", "slots/"+one.GetId(), "", &combinev1.DeleteAppStateSlotResponse{}) })
		w := e.runtime("PUT", "writes/"+open.GetWriteId()+"/files/"+sum("later"), g, io.MultiReader(strings.NewReader("later"), body), nil)
		e.want(w, http.StatusNotFound, "not_found", nil)
		e.want(e.complete(g, open.GetWriteId()), http.StatusNotFound, "not_found", nil)
		e.stored(1)
		if got := e.load(grantFor("ann", two)); got.GetRevision() != 1 {
			e.Errorf("the other slot = %v", got)
		}
	})
}

// readerFunc runs once, at the end of a body.
type readerFunc func()

func (f readerFunc) Read([]byte) (int, error) {
	f()
	return 0, io.EOF
}

func TestSweep(t *testing.T) {
	onStores(t, func(e *env) {
		g := grantFor("ann", e.create("ann", "prj_1", "app1", buildA, "one"))
		e.save(g, 0, "k1", "a", "kept")
		begun := e.begin(g, 1, "k2", index("a", "dropped", "b", "never sent"))
		e.put(g, begun.GetWriteId(), "dropped")
		stale := filepath.Join(e.dir, incompleteDir, "old")
		if err := os.WriteFile(stale, nil, 0o600); err != nil {
			e.Fatal(err)
		}
		if err := os.Chtimes(stale, time.Time{}, time.Now().Add(-2*appstate.WriteTTL)); err != nil {
			e.Fatal(err)
		}
		sweep := func() {
			e.Helper()
			if err := e.m.Sweep(context.Background()); err != nil {
				e.Fatal(err)
			}
		}
		sweep()
		e.stored(2)

		now := e.m.Clock()
		e.m.SetClock(func() time.Time { return now().Add(appstate.WriteTTL) })
		e.want(e.complete(g, begun.GetWriteId()), http.StatusNotFound, "not_found", nil)

		// Without the folder nothing is forgotten, so the file goes later.
		if err := os.Rename(e.dir, e.dir+"-away"); err != nil {
			e.Fatal(err)
		}
		if err := e.m.Sweep(context.Background()); err != nil {
			e.Fatal(err)
		}
		if err := os.Rename(e.dir+"-away", e.dir); err != nil {
			e.Fatal(err)
		}
		e.stored(2)
		sweep()
		e.stored(1)
		// The result of a finished write lasts longer.
		if again := e.begin(g, 0, "k1", index("a", "kept")); again.GetSnapshot().GetRevision() != 1 {
			e.Errorf("retry = %v", again)
		}
		e.save(g, 1, "k2", "a", "a new write with an expired key")
	})
}

func TestLostFile(t *testing.T) {
	onStores(t, func(e *env) {
		g := grantFor("ann", e.create("ann", "prj_1", "app1", buildA, "one"))
		snap := e.save(g, 0, "k1", "a", "lost")
		if err := os.Remove(e.object("ann", sum("lost"))); err != nil {
			e.Fatal(err)
		}
		e.want(e.runtime("GET", "snapshots/"+snap.GetId()+"/files/"+sum("lost"), g, nil, nil), http.StatusInternalServerError, "internal", nil)
		// The next write repairs it.
		e.save(g, 1, "k2", "a", "lost")
		if w := e.runtime("GET", "snapshots/"+snap.GetId()+"/files/"+sum("lost"), g, nil, nil); w.Body.String() != "lost" {
			e.Errorf("file = %d %s", w.Code, w.Body)
		}

		if err := os.RemoveAll(e.dir); err != nil {
			e.Fatal(err)
		}
		e.want(e.runtime("POST", "writes", nil, beginBody(g, 2, "k3", nil), nil), http.StatusServiceUnavailable, "storage_unavailable", nil)
		e.want(e.runtime("GET", "snapshots/"+snap.GetId()+"/files/"+sum("lost"), g, nil, nil), http.StatusServiceUnavailable, "storage_unavailable", nil)
	})
}

func TestWriteRules(t *testing.T) {
	onStores(t, func(e *env) {
		g := grantFor("ann", e.create("ann", "prj_1", "app1", buildA, "one"))
		one := func(path string, size int64) []*combinev1.AppStateFile {
			return []*combinev1.AppStateFile{{Path: path, Sha256: buildA, Size: size}}
		}
		var many []*combinev1.AppStateFile
		for i := range e.limits.SnapshotFiles + 1 {
			many = append(many, index(fmt.Sprint(i), "")...)
		}
		long := strings.Repeat("a", appstate.MaxPathLength)
		for name, files := range map[string][]*combinev1.AppStateFile{
			"empty path": one("", 1), "long path": one(long+"a", 1), "backslash": one(`a\b`, 1), "control": one("a\x1fb", 1),
			"delete": one("a\x7f", 1), "not NFC": one("A\u0308", 1), "absolute": one("/a", 1), "folder": one("a/", 1),
			"empty segment": one("a//b", 1), "dot": one("a/./b", 1), "dots": one("../a", 1), "negative size": one("a", -1),
			"no hash": {{Path: "a"}}, "upper-case hash": {{Path: "a", Sha256: strings.ToUpper(buildA)}},
			"twice": index("a", "x", "b", "y", "a", "z"), "two sizes": append(one("a", 1), one("b", 2)...),
		} {
			if w := e.runtime("POST", "writes", nil, beginBody(g, 0, "k", files), nil); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), appstate.CodeInvalidState) {
				e.Errorf("%s = %d %s", name, w.Code, w.Body)
			}
		}
		half := e.limits.SnapshotBytes / 2
		for name, files := range map[string][]*combinev1.AppStateFile{
			"many files": many, "large file": one("a", e.limits.SnapshotBytes+1), "overflow": append(one("a", 1<<62), one("b", 1<<62)...),
			"large sum": append(one("a", half), append(one("b", half), index("c", "x")...)...), "large index": one(strings.Repeat("a", maxIndexBody), 1),
		} {
			if w := e.runtime("POST", "writes", nil, beginBody(g, 0, "k", files), nil); w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), appstate.CodeTooLarge) {
				e.Errorf("%s = %d %s", name, w.Code, w.Body)
			}
		}
		for name, body := range map[string]string{
			"no revision":       encode(&combinev1.BeginAppStateWriteRequest{Grant: g, IdempotencyKey: "k"}),
			"negative revision": encode(&combinev1.BeginAppStateWriteRequest{Grant: g, IdempotencyKey: "k", ExpectedRevision: proto.Int64(-1)}),
			"no key":            encode(&combinev1.BeginAppStateWriteRequest{Grant: g, ExpectedRevision: proto.Int64(0)}),
			"long key":          encode(&combinev1.BeginAppStateWriteRequest{Grant: g, ExpectedRevision: proto.Int64(0), IdempotencyKey: long}),
			"control in key":    encode(&combinev1.BeginAppStateWriteRequest{Grant: g, ExpectedRevision: proto.Int64(0), IdempotencyKey: "a\n"}),
			"not JSON":          "x",
		} {
			if w := e.runtime("POST", "writes", nil, strings.NewReader(body), nil); w.Code != http.StatusBadRequest {
				e.Errorf("%s = %d %s", name, w.Code, w.Body)
			}
		}
		e.begin(g, 0, "fits", index("a", "1234", "b", "5678"))
		e.limits.SnapshotFiles = 1
		e.want(e.runtime("POST", "writes", nil, beginBody(g, 0, "k", index("a", "1", "b", "2")), nil), http.StatusRequestEntityTooLarge, "too_large", nil)
		e.limits.SnapshotFiles, e.limits.SnapshotBytes = 256, 7
		e.want(e.runtime("POST", "writes", nil, beginBody(g, 0, "k", index("a", "1234", "b", "5678")), nil), http.StatusRequestEntityTooLarge, "too_large", nil)
		e.limits.SnapshotBytes = 32 << 20
		// The limits themselves are fine.
		e.begin(g, 0, "k", append(one(long, half), append(one("b", half), many[3:]...)...))
	})
}
