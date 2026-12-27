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
