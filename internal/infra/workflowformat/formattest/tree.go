package formattest

import (
	"context"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Tree is a commit in memory. It records what is read from it.
type Tree struct {
	files map[string]domain.WorkflowFile
	// Read has the paths of the blobs that were read, and ReadBytes their size.
	Read      []string
	ReadBytes int64
	// Err is returned by every method that can fail, if it is set.
	Err error
}

var _ domain.WorkflowCommitTree = (*Tree)(nil)

// NewTree returns a commit with files. A file without a mode is a normal one.
func NewTree(files ...domain.WorkflowFile) *Tree {
	t := &Tree{files: map[string]domain.WorkflowFile{}}
	for _, f := range files {
		if f.Mode == 0 {
			f.Mode = domain.GitModeFile
		}
		t.files[f.Path] = f
	}
	return t
}

// File returns a file for NewTree.
func File(path, content string) domain.WorkflowFile {
	return domain.WorkflowFile{Path: path, Mode: domain.GitModeFile, Raw: []byte(content)}
}

// Commit implements domain.WorkflowCommitTree.
func (*Tree) Commit() string { return "4b825dc642cb6eb9a060e54bf8d69288fbee4904" }

func entry(f domain.WorkflowFile) domain.WorkflowTreeEntry {
	return domain.WorkflowTreeEntry{Path: f.Path, Mode: f.Mode, Size: int64(len(f.Raw))}
}

// Entry implements domain.WorkflowCommitTree.
func (t *Tree) Entry(ctx context.Context, name string) (domain.WorkflowTreeEntry, error) {
	if t.Err != nil {
		return domain.WorkflowTreeEntry{}, t.Err
	}
	if f, ok := t.files[name]; ok {
		return entry(f), nil
	}
	for p := range t.files {
		if strings.HasPrefix(p, name+"/") {
			return domain.WorkflowTreeEntry{Path: name, Mode: domain.GitModeDirectory}, nil
		}
	}
	return domain.WorkflowTreeEntry{}, domain.ErrFileNotFound
}

// List implements domain.WorkflowCommitTree.
func (t *Tree) List(ctx context.Context, dir string, limit int) ([]domain.WorkflowTreeEntry, error) {
	if t.Err != nil {
		return nil, t.Err
	}
	found := map[string]domain.WorkflowTreeEntry{}
	for p, f := range t.files {
		rest, ok := p, true
		if dir != "" {
			rest, ok = strings.CutPrefix(p, dir+"/")
		}
		if !ok {
			continue
		}
		name, _, nested := strings.Cut(rest, "/")
		e := entry(f)
		if nested {
			e = domain.WorkflowTreeEntry{Path: path.Join(dir, name), Mode: domain.GitModeDirectory}
		}
		found[e.Path] = e
	}
	if len(found) == 0 {
		return nil, domain.ErrFileNotFound
	}
	if len(found) > limit {
		return nil, domain.ErrWorkflowLimit
	}
	var out []domain.WorkflowTreeEntry
	for _, e := range found {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b domain.WorkflowTreeEntry) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// ReadBlob implements domain.WorkflowCommitTree.
func (t *Tree) ReadBlob(ctx context.Context, name string, limit int64) ([]byte, error) {
	if t.Err != nil {
		return nil, t.Err
	}
	f, ok := t.files[name]
	if !ok {
		return nil, domain.ErrFileNotFound
	}
	if int64(len(f.Raw)) > limit {
		return nil, domain.ErrWorkflowLimit
	}
	t.Read = append(t.Read, name)
	t.ReadBytes += int64(len(f.Raw))
	return slices.Clone(f.Raw), nil
}

// Diagnostic returns the first diagnostic with a code, and fails the test if there is
// none.
func Diagnostic(t *testing.T, diags []domain.WorkflowDiagnostic, code domain.WorkflowDiagnosticCode) domain.WorkflowDiagnostic {
	t.Helper()
	for _, d := range diags {
		if d.Code == code {
			return d
		}
	}
	t.Fatalf("no diagnostic %s in %v", code, diags)
	return domain.WorkflowDiagnostic{}
}
