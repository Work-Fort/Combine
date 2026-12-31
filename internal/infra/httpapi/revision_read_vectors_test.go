package web

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/tests/testgit"
)

// The shared vectors of combine/v1/revision_read.proto.
type readVectors struct {
	CacheControl string `json:"cache_control"`
	PageLimits   []struct {
		Limit   int `json:"limit"`
		Entries int `json:"entries"`
	} `json:"page_limits"`
	Windows []struct {
		Total    int64 `json:"total"`
		Offset   int64 `json:"offset"`
		MaxBytes int   `json:"max_bytes"`
		Status   int   `json:"status"`
		Length   int64 `json:"length"`
		EOF      bool  `json:"eof"`
	} `json:"windows"`
	Errors []struct {
		Status int            `json:"status"`
		Body   map[string]any `json:"body"`
	} `json:"errors"`
	World struct {
		Limits struct {
			Entries int   `json:"scanned_entries"`
			Bytes   int64 `json:"scanned_bytes"`
		} `json:"limits"`
		States map[string]map[string]struct {
			ID            string            `json:"id"`
			DefaultBranch string            `json:"default_branch"`
			Refs          map[string]string `json:"refs"`
			HiddenRefs    map[string]string `json:"hidden_refs"`
		} `json:"states"`
		Commits map[string]struct {
			Tree    string   `json:"tree"`
			Parents []string `json:"parents"`
		} `json:"commits"`
		Trees map[string][]struct {
			Name []byte `json:"name"`
			Mode string `json:"mode"`
			Oid  string `json:"oid"`
		} `json:"trees"`
		Blobs map[string]struct {
			Size int64  `json:"size_bytes"`
			Fill string `json:"fill"`
			Tail []byte `json:"tail"`
		} `json:"blobs"`
		PageTokens map[string]struct {
			Commit string `json:"commit_sha"`
			Path   []byte `json:"path_bytes"`
			After  int    `json:"after"`
		} `json:"page_tokens"`
	} `json:"world"`
	Sequences []struct {
		ID    string `json:"id"`
		Calls []struct {
			Route  string         `json:"route"`
			State  string         `json:"state"`
			Caller string         `json:"caller"`
			Grants []string       `json:"grants"`
			Status int            `json:"status"`
			Body   map[string]any `json:"body"`
		} `json:"calls"`
	} `json:"sequences"`
}

func loadReadVectors(t *testing.T) *readVectors {
	t.Helper()
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatalf("find Proto: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "combine_revision_read.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v readVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

// readWorld is a Combine in one of the states of the vectors. Git is real.
type readWorld struct {
	states  map[string]map[string]*domain.Repo
	readers map[string]domain.RevisionReader
	state   string
	domain.RevisionReader
	// ours has what the vectors call otherwise: commits, whose dates they don't have,
	// repositories and page tokens.
	ours map[string]string
}

func (w *readWorld) GetRepoByName(_ context.Context, name string) (*domain.Repo, error) {
	if r := w.states[w.state][name]; r != nil {
		return r, nil
	}
	return nil, domain.ErrRepoNotFound
}

func (w *readWorld) enter(state string) { w.state, w.RevisionReader = state, w.readers[state] }

func (w *readWorld) here(s string) string {
	for theirs, ours := range w.ours {
		s = strings.ReplaceAll(s, theirs, ours)
	}
	return s
}

func newReadWorld(t *testing.T, v *readVectors) *readWorld {
	t.Helper()
	w := &readWorld{states: map[string]map[string]*domain.Repo{}, readers: map[string]domain.RevisionReader{}, ours: map[string]string{}}
	dir := t.TempDir()
	objects := testgit.New(t, filepath.Join(dir, "objects.git"))
	for id, b := range v.World.Blobs {
		// Some IDs are made up, so the content is stored as if it had them. Nobody can make
		// all of the largest one: its start is there, and Git fails after that.
		content := strings.Repeat(b.Fill, int(min(b.Size-int64(len(b.Tail)), 1<<20))) + string(b.Tail)
		objects.CutBlob(id, b.Size, content)
	}
	for id, tree := range v.World.Trees {
		var entries []testgit.Entry
		for _, e := range tree {
			entries = append(entries, testgit.Entry{Mode: e.Mode, Name: string(e.Name), ID: e.Oid})
		}
		if got := objects.Tree(entries...); got != id {
			t.Fatalf("tree %s is %s", id, got)
		}
	}
	var commit func(id string) string
	commit = func(id string) string {
		if w.ours[id] == "" {
			c := v.World.Commits[id]
			var parents []string
			for _, p := range c.Parents {
				parents = append(parents, commit(p))
			}
			w.ours[id] = objects.Commit(c.Tree, id, parents...)
		}
		return w.ours[id]
	}
	for id := range v.World.Commits {
		commit(id)
	}
	for state, repos := range v.World.States {
		w.states[state] = map[string]*domain.Repo{}
		here := git.NewRepositories(filepath.Join(dir, state))
		w.readers[state] = git.Revisions{Repos: here}
		for name, r := range repos {
			number, err := strconv.ParseInt(strings.TrimPrefix(r.ID, "repo_"), 10, 64)
			if err != nil || r.DefaultBranch != "main" {
				t.Fatalf("%s: %v", name, err)
			}
			w.ours[r.ID] = strconv.FormatInt(number, 10)
			w.states[state][name] = &domain.Repo{ID: number, Name: name}
			refs := maps.Clone(r.Refs)
			maps.Copy(refs, r.HiddenRefs)
			for ref, id := range refs {
				refs[ref] = commit(id)
			}
			bare := testgit.New(t, here.Path(name))
			bare.Borrow(objects)
			bare.SetRefs(refs)
		}
	}
	w.enter("initial")
	return w
}

// All sequences of Proto's contract tests, through the real routes, service and Git.
func TestRevisionReadContractSequences(t *testing.T) {
	v := loadReadVectors(t)
	seen := map[string]bool{}
	for _, seq := range v.Sequences {
		t.Run(seq.ID, func(t *testing.T) {
			w := newReadWorld(t, v)
			s := newRevisionServer(t, openTestStore(t), w, w, domain.RevisionLimits{Entries: v.World.Limits.Entries, Bytes: v.World.Limits.Bytes})
			s.grant("alice", "repo:read:app")
			for theirs, c := range v.World.PageTokens {
				path := w.here("/api/v1/repos/app/revisions/"+c.Commit+"/tree?repo_id=repo_1&limit=") + strconv.Itoa(c.After) + "&path=" + string(c.Path)
				var page struct {
					Token string `json:"next_page_token"`
				}
				if err := json.Unmarshal(s.get("alice", path).Body.Bytes(), &page); err != nil || page.Token == "" {
					t.Fatalf("no token %s: %v", theirs, err)
				}
				w.ours[theirs] = page.Token
			}
			for i, c := range seq.Calls {
				w.enter(c.State)
				grants := make([]string, len(c.Grants))
				for j, g := range c.Grants {
					// Combine has no pr:create. It stands for any other right.
					grants[j] = strings.Replace(g, "pr:create:", "pr:write:", 1)
				}
				s.grant("alice", grants...)
				if c.Caller != "" {
					s.grant(c.Caller, grants...)
				}
				rec := s.get(c.Caller, w.here(strings.TrimPrefix(c.Route, "GET ")))
				var got, want map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
					t.Fatalf("call %d: %s: %v", i, rec.Body, err)
				}
				raw, err := json.Marshal(c.Body)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal([]byte(w.here(string(raw))), &want); err != nil {
					t.Fatal(err)
				}
				if rec.Code != c.Status || !reflect.DeepEqual(got, want) {
					t.Errorf("call %d %.250s (%s, %v)\n got %d %.600v\nwant %d %.600v", i, c.Route, c.State, c.Grants, rec.Code, got, c.Status, want)
				}
				if code, ok := c.Body["code"].(string); ok {
					seen[code] = true
				}
			}
		})
	}
	for _, e := range v.Errors {
		code := e.Body["code"].(string)
		if !seen[code] && code != "timeout" && code != "internal" {
			t.Errorf("no call answers %s", code)
		}
	}
}

func TestRevisionReadContractLimitsAndErrors(t *testing.T) {
	v := loadReadVectors(t)
	if v.CacheControl != "private, no-store" {
		t.Errorf("Cache-Control = %q", v.CacheControl)
	}
	for _, p := range v.PageLimits {
		if got := domain.RevisionPageSize(p.Limit); got != p.Entries {
			t.Errorf("limit %d gives %d entries, want %d", p.Limit, got, p.Entries)
		}
	}
	for _, c := range v.Windows {
		n, err := domain.DefaultRevisionLimits().Window(c.Total, c.Offset, c.MaxBytes)
		status := http.StatusOK
		switch {
		case errors.Is(err, domain.ErrRevisionRequest):
			status = http.StatusBadRequest
		case errors.Is(err, domain.ErrRevisionLimit):
			status = http.StatusRequestEntityTooLarge
		}
		if status != c.Status || n != c.Length || err == nil && (c.Offset+n == c.Total) != c.EOF {
			t.Errorf("%+v: %d bytes, %v", c, n, err)
		}
	}
	known := map[string]bool{}
	for _, r := range revisionRefusals {
		known[strconv.Itoa(r.status)+r.code+r.text] = true
	}
	known["500internalgit request failed"] = true
	for _, e := range v.Errors {
		key := strconv.Itoa(e.Status) + e.Body["code"].(string) + e.Body["error"].(string)
		if !known[key] {
			t.Errorf("no refusal is %s", key)
		}
		delete(known, key)
	}
	if len(known) > 0 {
		t.Errorf("the contract doesn't have %v", known)
	}
}
