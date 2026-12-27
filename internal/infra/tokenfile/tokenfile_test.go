package tokenfile

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestCheckUpstreamTokenPath(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(filepath.Join(real, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(root, "outside"), filepath.Join(real, "data", "tok")} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The directory may itself be a symlink, as /var/run is.
	dir := filepath.Join(root, "dir")
	for link, target := range map[string]string{
		dir:                             real,
		filepath.Join(real, "in"):       "data/tok", // as Kubernetes mounts secrets
		filepath.Join(real, "out"):      "../outside",
		filepath.Join(real, "outdir"):   root,
		filepath.Join(real, "dangling"): "../missing",
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}

	for _, p := range []string{"data/tok", "in", "missing", "missing/too", "data/../in", "..dots"} {
		if err := domain.CheckUpstreamTokenPath(dir+"/"+p, dir, Reader{}); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{"../outside", "out", "outdir/outside", "outdir/missing", "dangling", "", "."} {
		if err := domain.CheckUpstreamTokenPath(dir+"/"+p, dir, Reader{}); err == nil {
			t.Errorf("allowed %q", p)
		}
	}
	for _, c := range [][2]string{{"in", dir}, {dir + "x/in", dir}, {dir + "/in", ""}, {dir + "/in", "dir"}} {
		if err := domain.CheckUpstreamTokenPath(c[0], c[1], Reader{}); err == nil {
			t.Errorf("allowed %q in %q", c[0], c[1])
		}
	}
	if err := domain.CheckUpstreamTokenPath("/a/missing/tok", "/a/missing", Reader{}); err != nil {
		t.Errorf("directory that does not exist yet: %v", err)
	}
}
