package appstate

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The module must be able to move to a service of its own: only two files named appstate.go
// import it, it imports nothing of Combine, and no other code uses its tables.
func TestModuleIsSeparate(t *testing.T) {
	const (
		combine = "github.com/Work-Fort/Combine/"
		self    = combine + "internal/app/appstate"
	)
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	table := regexp.MustCompile(`\bapp_state_[a-z]`)
	connected, files := false, 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "node_modules" || name == "build" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		ext := filepath.Ext(rel)
		if ext != ".go" && ext != ".sql" {
			return nil
		}
		files++
		inside := strings.HasPrefix(rel, "internal/app/appstate/")
		if !inside {
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if m := table.Find(src); m != nil {
				t.Errorf("%s names a table of the module (%s...)", rel, m)
			}
		}
		if ext != ".go" {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			pkg, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			isSelf := pkg == self || strings.HasPrefix(pkg, self+"/")
			switch {
			case inside && strings.HasPrefix(pkg, combine) && !isSelf:
				t.Errorf("%s imports %s of Combine", rel, pkg)
			case !inside && isSelf && rel != "cmd/appstate.go" && rel != "internal/runtime/appstate.go":
				t.Errorf("%s imports %s; only cmd/appstate.go and internal/runtime/appstate.go may", rel, pkg)
			case !inside && isSelf:
				connected = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !connected || files < 100 {
		t.Errorf("the check looked in the wrong place: %d files, their connection found: %t", files, connected)
	}
}
