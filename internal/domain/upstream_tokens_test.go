package domain

import "testing"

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
