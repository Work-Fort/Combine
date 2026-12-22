package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Names that leave the root are refused by every method.
func TestLocalStorageStaysBelowRoot(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewLocalStorage(filepath.Join(dir, "root"))
	if _, err := s.Put("objects/ok", strings.NewReader("ok")); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"../secret", "objects/../../secret", secret, ""} {
		_, openErr := s.Open(name)
		_, statErr := s.Stat(name)
		_, existsErr := s.Exists(name)
		_, putErr := s.Put(name, strings.NewReader("changed"))
		for method, err := range map[string]error{
			"Open": openErr, "Stat": statErr, "Exists": existsErr, "Put": putErr,
			"Delete": s.Delete(name), "Rename from": s.Rename(name, "objects/new"), "Rename to": s.Rename("objects/ok", name),
		} {
			if !errors.Is(err, ErrInvalidName) {
				t.Errorf("%s(%q) = %v", method, name, err)
			}
		}
	}

	if got, err := os.ReadFile(secret); err != nil || string(got) != "secret" {
		t.Errorf("secret = %q, %v", got, err)
	}
	if ok, err := s.Exists("objects/ok"); err != nil || !ok {
		t.Errorf("objects/ok: %v, %v", ok, err)
	}
}
