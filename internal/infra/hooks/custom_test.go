package hooks

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunCustom(t *testing.T) {
	h := Hooks{DataPath: t.TempDir()}
	dir := filepath.Join(h.DataPath, "hooks")
	if err := os.MkdirAll(filepath.Join(dir, "post-update"), 0o700); err != nil {
		t.Fatal(err)
	}
	const script = "#!/bin/sh\necho \"$1 $(cat)\"\necho problem >&2\n"
	for name, mode := range map[string]os.FileMode{"update": 0o700, "pre-receive": 0o600} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), mode); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{
		"update":       "arg input\n",
		"pre-receive":  "", // not executable
		"post-update":  "", // a directory
		"post-receive": "", // missing
	} {
		var out, errOut bytes.Buffer
		if err := h.RunCustom(t.Context(), name, []string{"arg"}, strings.NewReader("input"), &out, &errOut); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if out.String() != want || (errOut.String() != "") != (want != "") {
			t.Errorf("%s: output %q, %q", name, &out, &errOut)
		}
	}
}

// The config of the server is for Combine's own hook only.
func TestRunCustomWithoutServerConfig(t *testing.T) {
	h := Hooks{DataPath: t.TempDir()}
	path := filepath.Join(h.DataPath, "hooks", "update")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nenv\n"), 0o700); err != nil { //nolint:gosec // it is a program
		t.Fatal(err)
	}
	t.Setenv("COMBINE_HOOK_CONFIG", "the-config")
	t.Setenv("COMBINE_REPO_NAME", "app")
	var out bytes.Buffer
	if err := h.RunCustom(t.Context(), "update", nil, strings.NewReader(""), &out, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Contains(got, "HOOK_CONFIG") || strings.Contains(got, "the-config") || !strings.Contains(got, "COMBINE_REPO_NAME=app") {
		t.Errorf("environment:\n%s", got)
	}
}
