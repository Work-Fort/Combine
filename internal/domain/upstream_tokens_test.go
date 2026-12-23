package domain

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseUpstreamTokenFiles(t *testing.T) {
	for _, tc := range []struct{ raw, baseDir, want string }{
		{"Work-Fort=/s/wf, Kazatronics=/s/kz,KazW=kazw.tok, VoidableUI=/s/v,/s/default", "/data", "kazatronics=/s/kz,kazw=/data/kazw.tok,voidableui=/s/v,work-fort=/s/wf,/s/default"},
		{"token", "/data", "/data/token"}, // a single path, the oldest form
		{"acme=/s/../s/a", "", "acme=/s/a"},
		{" , ", "", ""},
		{"acme=/s/a,\n  /s/default\n", "", "acme=/s/a,/s/default"}, // a YAML block, wrapped after the comma
	} {
		f, err := ParseUpstreamTokenFiles(tc.raw, tc.baseDir)
		if err != nil || f.String() != tc.want {
			t.Errorf("%q = %q, %v, want %q", tc.raw, f, err, tc.want)
			continue
		}
		if again, err := ParseUpstreamTokenFiles(f.String(), ""); err != nil || again.String() != tc.want {
			t.Errorf("round trip of %q = %q, %v", tc.want, again, err)
		}
	}

	for _, bad := range []string{"/a,/b", "=/a", "Work-Fort=", "a/b=/x", "kazw=/a,KazW=/b", "a=/x\nb=/y", "a=/x\r/y", "a=/x\x00"} {
		if _, err := ParseUpstreamTokenFiles(bad, "/data"); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, relative := range []string{"token", "acme=token"} {
		if _, err := ParseUpstreamTokenFiles(relative, ""); err == nil {
			t.Errorf("accepted %q without a base directory", relative)
		}
	}
}

func TestUpstreamTokenFilesFor(t *testing.T) {
	f := UpstreamTokenFiles{Default: "/d", Owners: map[string]string{"acme": "/a"}}
	if f.For("ACME") != "/a" || f.For("other") != "/d" || (UpstreamTokenFiles{}).For("acme") != "" {
		t.Error("wrong token file")
	}
}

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
		if err := CheckUpstreamTokenPath(dir+"/"+p, dir); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{"../outside", "out", "outdir/outside", "outdir/missing", "dangling", "", "."} {
		if err := CheckUpstreamTokenPath(dir+"/"+p, dir); err == nil {
			t.Errorf("allowed %q", p)
		}
	}
	for _, c := range [][2]string{{"in", dir}, {dir + "x/in", dir}, {dir + "/in", ""}, {dir + "/in", "dir"}} {
		if err := CheckUpstreamTokenPath(c[0], c[1]); err == nil {
			t.Errorf("allowed %q in %q", c[0], c[1])
		}
	}
	if err := CheckUpstreamTokenPath("/a/missing/tok", "/a/missing"); err != nil {
		t.Errorf("directory that does not exist yet: %v", err)
	}
}
