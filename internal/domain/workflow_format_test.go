package domain_test

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestFindWorkflowCycles(t *testing.T) {
	for _, tc := range []struct {
		graph string // "a:b,c" for each node
		want  [][]string
	}{
		{"", nil},
		{"a:b b:c c:", nil},
		{"a:b,c b:d c:d d:", nil},
		{"a:a", [][]string{{"a"}}},
		{"a:gone", nil},
		{"a:b b:a", [][]string{{"a", "b"}}},
		{"start:c a:b b:c c:a", [][]string{{"a", "b", "c"}}},
		{"a:b,c b:c c:a", [][]string{{"a", "c"}}},
		{"a:b b:a,c c:d d:c", [][]string{{"a", "b"}, {"c", "d"}}},
	} {
		edges := map[string][]string{}
		var nodes []string
		for _, n := range strings.Fields(tc.graph) {
			name, to, _ := strings.Cut(n, ":")
			nodes = append(nodes, name)
			if to != "" {
				edges[name] = strings.Split(to, ",")
			}
		}
		if got := domain.FindWorkflowCycles(nodes, func(n string) []string { return edges[n] }); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.graph, got, tc.want)
		}
	}
}

// A long chain in which every node also leads back to the start has as many cycles as
// nodes.
func TestFindWorkflowCyclesOfALargeGraph(t *testing.T) {
	const n = 50_000
	nodes := make([]string, n)
	for i := range nodes {
		nodes[i] = strconv.Itoa(i)
	}
	got := domain.FindWorkflowCycles(nodes, func(s string) []string {
		i, _ := strconv.Atoi(s)
		return []string{strconv.Itoa(i + 1), "0"}
	})
	if !reflect.DeepEqual(got, [][]string{{"0"}}) {
		t.Errorf("%d cycles", len(got))
	}
}

func TestCleanWorkflowPath(t *testing.T) {
	for _, tc := range []struct {
		dir, name, want string
		ok              bool
	}{
		{"", "./a/b", "a/b", true},
		{"a", "../b", "b", true},
		{"", "./", "", true},
		{"a", "..", "", true},
		{"", "../a", "", false},
		{"a", "../../b", "", false},
		{"", "/etc", "", false},
		{"", "a\x00", "", false},
		{"", "..a", "..a", true},
	} {
		if got, ok := domain.CleanWorkflowPath(tc.dir, tc.name); got != tc.want || ok != tc.ok {
			t.Errorf("%q in %q: %q, %v", tc.name, tc.dir, got, ok)
		}
	}
}

// carelessTree ignores the limits that it is given, and gives no sizes.
type carelessTree struct{ content string }

func (carelessTree) Commit() string { return "" }

func (carelessTree) Entry(context.Context, string) (domain.WorkflowTreeEntry, error) {
	return domain.WorkflowTreeEntry{}, domain.ErrFileNotFound
}

func (carelessTree) List(context.Context, string, int) ([]domain.WorkflowTreeEntry, error) {
	return make([]domain.WorkflowTreeEntry, 3), nil
}

func (c carelessTree) ReadBlob(context.Context, string, int64) ([]byte, error) {
	return []byte(c.content), nil
}

func TestWorkflowTreeReaderEnforcesLimits(t *testing.T) {
	r := domain.NewWorkflowTreeReader(carelessTree{"12345"}, domain.WorkflowLimits{MaxBlobBytes: 5, MaxTotalBytes: 12, MaxFiles: 10, MaxEntries: 5})
	e := domain.WorkflowTreeEntry{Path: "a", Mode: domain.GitModeFile}
	for i, ok := range []bool{true, true, false} {
		if _, err := r.Read(t.Context(), e); (err == nil) != ok || !ok && !errors.Is(err, domain.ErrWorkflowLimit) {
			t.Errorf("read %d: %v", i, err)
		}
	}
	for i, ok := range []bool{true, false} {
		if _, err := r.List(t.Context(), ""); (err == nil) != ok || !ok && !errors.Is(err, domain.ErrWorkflowLimit) {
			t.Errorf("list %d: %v", i, err)
		}
	}
	r = domain.NewWorkflowTreeReader(carelessTree{"123456"}, domain.WorkflowLimits{MaxBlobBytes: 5})
	if _, err := r.Read(t.Context(), e); !errors.Is(err, domain.ErrWorkflowLimit) {
		t.Errorf("large file: %v", err)
	}
}

func TestWorkflowLimitsOrDefaults(t *testing.T) {
	d := domain.DefaultWorkflowLimits()
	if d.MaxMatrixJobs != 256 {
		t.Errorf("MaxMatrixJobs is %d", d.MaxMatrixJobs)
	}
	if got := (domain.WorkflowLimits{MaxMatrixJobs: -1}).OrDefaults(); got != d {
		t.Errorf("got %+v, want the defaults", got)
	}
	if got := (domain.WorkflowLimits{MaxMatrixJobs: 3}).OrDefaults().MaxMatrixJobs; got != 3 {
		t.Errorf("MaxMatrixJobs is %d, want 3", got)
	}
}

func TestGitFileMode(t *testing.T) {
	if s := domain.GitModeDirectory.String(); s != "040000" {
		t.Error(s)
	}
	for m, want := range map[domain.GitFileMode]bool{
		domain.GitModeFile: true, domain.GitModeExecutable: true, 0o100664: true,
		domain.GitModeSymlink: false, domain.GitModeSubmodule: false, domain.GitModeDirectory: false,
	} {
		if m.Regular() != want {
			t.Errorf("%s: %v", m, !want)
		}
	}
}
