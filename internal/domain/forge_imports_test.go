package domain_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Only the adapter knows GitHub. The domain, the application and the HTTP API
// use the forge ports, so that another forge can be added. Tests may plug the
// adapter in.
func TestGitHubStaysBehindTheForgePort(t *testing.T) {
	const adapter = "github.com/Work-Fort/Combine/internal/infra/github"
	for _, dir := range []string{"internal/domain", "internal/app", "internal/infra/httpapi"} {
		checked := 0
		err := filepath.WalkDir(filepath.Join("../..", dir), func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			checked++
			for _, imp := range file.Imports {
				if p, _ := strconv.Unquote(imp.Path.Value); p == adapter || strings.HasPrefix(p, adapter+"/") {
					t.Errorf("%s imports %s; use the ports in internal/domain", path, p)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if checked == 0 {
			t.Errorf("no Go files in %s", dir)
		}
	}
}
