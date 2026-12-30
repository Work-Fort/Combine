// Package formattest is the conformance suite of domain.WorkflowFormat adapters. Every
// adapter writes the fixtures in its own syntax and passes Run.
package formattest

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// At is a diagnostic that a fixture must have.
type At struct {
	Path         string
	Line, Column int
}

// Broken is a commit with one problem, and where the format must report it.
type Broken struct {
	Files []domain.WorkflowFile
	At    At
}

// Harness gives the suite a format and commits in its syntax.
type Harness struct {
	Format domain.WorkflowFormat
	// Valid has one plan without any diagnostics, with the jobs "build", then "test",
	// which needs "build". A step of "build" uses an action in the commit. It starts
	// for pushes to the branch "main" and by hand, and for nothing else. The commit
	// also has at least one file with code owners.
	Valid []domain.WorkflowFile

	NeedsCycle, CallCycle        Broken
	Expansion                    Broken // small, but huge once it is expanded
	ExternalReference            Broken
	MissingReference             Broken
	UnsupportedRunner            Broken
	UnknownKey, Malformed        Broken
	UnknownNeed, UnsupportedMode Broken
}

// Run tests a format.
func Run(t *testing.T, h Harness) {
	read := func(t *testing.T, limits domain.WorkflowLimits, files ...domain.WorkflowFile) (*domain.WorkflowSet, *Tree) {
		t.Helper()
		tree := NewTree(files...)
		set, err := h.Format.Read(t.Context(), tree, limits)
		if err != nil {
			t.Fatal(err)
		}
		checkSet(t, set, tree)
		return set, tree
	}
	none := domain.WorkflowLimits{}

	t.Run("name", func(t *testing.T) {
		if h.Format.Name() == "" {
			t.Error("the format has no name")
		}
	})

	t.Run("valid", func(t *testing.T) {
		set, tree := read(t, none, h.Valid...)
		if len(set.Diagnostics) > 0 {
			t.Errorf("diagnostics: %v", set.Diagnostics)
		}
		if set.Commit != tree.Commit() {
			t.Errorf("commit %q", set.Commit)
		}
		if len(set.Plans) != 1 {
			t.Fatalf("%d plans", len(set.Plans))
		}
		p := &set.Plans[0]
		if len(p.Jobs) != 2 || p.Jobs[0].ID != "build" || p.Jobs[1].ID != "test" {
			t.Fatalf("jobs: %+v", p.Jobs)
		}
		if n := p.Job("test").Needs; len(n) != 1 || n[0].Job != "build" || n[0].Location.Line < 1 {
			t.Errorf("needs of test: %+v", n)
		}
		if p.Job("missing") != nil {
			t.Error("there is a job that isn't in the file")
		}
		i := slices.IndexFunc(p.Job("build").Steps, func(s domain.WorkflowStep) bool { return s.Uses != nil })
		if i < 0 {
			t.Fatal("no step uses an action")
		}
		uses := p.Job("build").Steps[i].Uses
		if len(set.Actions) != 1 || uses.Kind != domain.WorkflowReferenceLocal || uses.Path != set.Actions[0].Path {
			t.Errorf("reference %+v, actions %+v", uses, set.Actions)
		}
		kinds := map[domain.RepoAutomationKind]bool{}
		for _, f := range set.Inventory.Files {
			kinds[f.Kind] = true
		}
		if !kinds[domain.RepoAutomationCodeOwners] || !kinds[domain.RepoAutomationLocalAction] {
			t.Errorf("inventory: %+v", set.Inventory.Files)
		}
	})

	t.Run("same result every time", func(t *testing.T) {
		a, _ := read(t, none, h.Valid...)
		b, _ := read(t, none, h.Valid...)
		if !reflect.DeepEqual(a, b) {
			t.Error("two reads of a commit differ")
		}
	})

	t.Run("modes are kept", func(t *testing.T) {
		files := slices.Clone(h.Valid)
		for i := range files {
			files[i].Mode = domain.GitModeExecutable
		}
		set, _ := read(t, none, files...)
		if len(set.Plans) != 1 || set.Plans[0].Mode != domain.GitModeExecutable {
			t.Errorf("plans: %+v", set.Plans)
		}
	})

	t.Run("match", func(t *testing.T) {
		set, _ := read(t, none, h.Valid...)
		before, _ := read(t, none, h.Valid...)
		for _, tc := range []struct {
			event domain.WorkflowEvent
			want  bool
		}{
			{domain.WorkflowEvent{Kind: domain.WorkflowEventPush, Branch: "main"}, true},
			{domain.WorkflowEvent{Kind: domain.WorkflowEventPush, Branch: "other"}, false},
			{domain.WorkflowEvent{Kind: domain.WorkflowEventManual}, true},
			{domain.WorkflowEvent{Kind: domain.WorkflowEventTag, Tag: "main"}, false},
			{domain.WorkflowEvent{Kind: domain.WorkflowEventPullRequest, Branch: "main", Activity: "opened"}, false},
			{domain.WorkflowEvent{Kind: domain.WorkflowEventSchedule}, false},
			{domain.WorkflowEvent{}, false},
		} {
			m := h.Format.Match(&set.Plans[0], tc.event)
			if m.Matched != tc.want || (m.Trigger != nil) != tc.want {
				t.Errorf("%+v: %+v", tc.event, m)
			}
		}
		if h.Format.Match(nil, domain.WorkflowEvent{Kind: domain.WorkflowEventManual}).Matched {
			t.Error("no plan matches")
		}
		if !reflect.DeepEqual(set, before) {
			t.Error("Match changed the plan")
		}
	})

	for _, tc := range []struct {
		code     domain.WorkflowDiagnosticCode
		severity domain.WorkflowSeverity
		fixture  Broken
	}{
		{domain.WorkflowNeedsCycle, domain.WorkflowSeverityError, h.NeedsCycle},
		{domain.WorkflowCallCycle, domain.WorkflowSeverityError, h.CallCycle},
		{domain.WorkflowExcessiveExpansion, domain.WorkflowSeverityError, h.Expansion},
		{domain.WorkflowUnresolvedReference, domain.WorkflowSeverityWarning, h.ExternalReference},
		{domain.WorkflowMissingReference, domain.WorkflowSeverityError, h.MissingReference},
		{domain.WorkflowUnsupportedRunner, domain.WorkflowSeverityError, h.UnsupportedRunner},
		{domain.WorkflowUnknownKey, domain.WorkflowSeverityError, h.UnknownKey},
		{domain.WorkflowMalformed, domain.WorkflowSeverityError, h.Malformed},
		{domain.WorkflowUnknownNeed, domain.WorkflowSeverityError, h.UnknownNeed},
		{domain.WorkflowUnsupportedFileMode, domain.WorkflowSeverityError, h.UnsupportedMode},
	} {
		t.Run(string(tc.code), func(t *testing.T) {
			if len(tc.fixture.Files) == 0 {
				t.Fatal("the harness has no fixture")
			}
			set, _ := read(t, none, tc.fixture.Files...)
			d := Diagnostic(t, set.Diagnostics, tc.code)
			if got := (At{d.Path, d.Line, d.Column}); got != tc.fixture.At {
				t.Errorf("reported at %+v, want %+v", got, tc.fixture.At)
			}
			if d.Severity != tc.severity || d.Message == "" {
				t.Errorf("diagnostic %v", d)
			}
			if tc.code == domain.WorkflowExcessiveExpansion && len(set.Plans) > 0 {
				t.Error("there is a plan for a file that was refused")
			}
		})
	}

	t.Run("limits", func(t *testing.T) {
		var total int64
		for _, f := range h.Valid {
			total += int64(len(f.Raw))
		}
		for name, limits := range map[string]domain.WorkflowLimits{
			"blob":    {MaxBlobBytes: 10},
			"total":   {MaxTotalBytes: total - 1},
			"files":   {MaxFiles: 1},
			"entries": {MaxEntries: 1},
		} {
			t.Run(name, func(t *testing.T) {
				set, tree := read(t, limits, h.Valid...)
				Diagnostic(t, set.Diagnostics, domain.WorkflowLimitExceeded)
				l := limits.OrDefaults()
				if len(tree.Read) > l.MaxFiles || tree.ReadBytes > l.MaxTotalBytes {
					t.Errorf("read %d files with %d bytes", len(tree.Read), tree.ReadBytes)
				}
				if name == "blob" && len(tree.Read) > 0 {
					t.Errorf("read %v", tree.Read)
				}
			})
		}
		t.Run("diagnostics", func(t *testing.T) {
			set, _ := read(t, domain.WorkflowLimits{MaxBlobBytes: 10, MaxDiagnostics: 2}, h.Valid...)
			Diagnostic(t, set.Diagnostics, domain.WorkflowDiagnosticsIncomplete)
			if len(set.Diagnostics) > 2 {
				t.Errorf("%d diagnostics", len(set.Diagnostics))
			}
		})
	})

	t.Run("empty commit", func(t *testing.T) {
		set, _ := read(t, none)
		if len(set.Plans)+len(set.Actions)+len(set.Inventory.Files)+len(set.Diagnostics) > 0 {
			t.Errorf("found %+v", set)
		}
	})

	t.Run("errors of the tree", func(t *testing.T) {
		tree := NewTree(h.Valid...)
		tree.Err = errors.New("the disk is gone")
		if _, err := h.Format.Read(t.Context(), tree, none); !errors.Is(err, tree.Err) {
			t.Errorf("error %v", err)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := h.Format.Read(ctx, NewTree(h.Valid...), none); !errors.Is(err, context.Canceled) {
			t.Errorf("error %v", err)
		}
	})
}

// checkSet checks what is true for the result of every commit.
func checkSet(t *testing.T, set *domain.WorkflowSet, tree *Tree) {
	t.Helper()
	same := func(f domain.WorkflowFile) {
		want := tree.files[f.Path]
		if f.Mode != want.Mode || !bytes.Equal(f.Raw, want.Raw) {
			t.Errorf("%s isn't as in the commit", f.Path)
		}
	}
	runnable := map[string]bool{}
	for _, p := range set.Plans {
		same(p.WorkflowFile)
		runnable[p.Path] = true
	}
	for _, f := range set.Inventory.Files {
		same(f.WorkflowFile)
		if runnable[f.Path] {
			t.Errorf("%s is a plan and in the inventory", f.Path)
		}
	}
	if !slices.IsSortedFunc(set.Plans, func(a, b domain.WorkflowPlan) int { return strings.Compare(a.Path, b.Path) }) ||
		!slices.IsSortedFunc(set.Inventory.Files, func(a, b domain.RepoAutomationFile) int { return strings.Compare(a.Path, b.Path) }) {
		t.Error("the files aren't sorted")
	}
	for _, d := range set.Diagnostics {
		f, isFile := tree.files[d.Path]
		switch {
		case d.Line == 0 && d.Column == 0:
			// The whole file or directory.
		case !isFile || d.Line < 1 || d.Column < 1 || d.Line > bytes.Count(f.Raw, []byte("\n"))+1:
			t.Errorf("the place doesn't exist: %v", d)
		}
	}
}
