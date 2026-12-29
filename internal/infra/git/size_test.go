package git

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestRepositoriesSize(t *testing.T) {
	repos := NewRepositories(t.TempDir())
	write := func(name string, size int) {
		t.Helper()
		p := filepath.Join(repos.Path("org/app"), name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repos.Size(t.Context(), "org/app"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("size of a missing repository: %v, want fs.ErrNotExist", err)
	}
	write("HEAD", 10)
	write("objects/pack/a.pack", 1000)
	// A link counts for nothing, wherever it goes.
	if err := os.Symlink("/", filepath.Join(repos.Path("org/app"), "link")); err != nil {
		t.Fatal(err)
	}
	if n, err := repos.Size(t.Context(), "org/app"); err != nil || n != 1010 {
		t.Errorf("size = %d, %v; want 1010", n, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := repos.Size(ctx, "org/app"); !errors.Is(err, context.Canceled) {
		t.Errorf("size after cancel: %v", err)
	}
	if os.Geteuid() == 0 {
		return // root reads everything
	}
	locked := filepath.Join(repos.Path("org/app"), "objects")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0o750) //nolint:errcheck
	if n, err := repos.Size(t.Context(), "org/app"); err == nil {
		t.Errorf("size of an unreadable repository = %d, want an error", n)
	}
}
