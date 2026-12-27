package domain

import (
	"testing"
)

func TestParseUpstreamTokenFiles(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"Work-Fort=/s/wf, Kazatronics=/s/kz,KazW=/s/kazw, VoidableUI=/s/v,/s/default", "kazatronics=/s/kz,kazw=/s/kazw,voidableui=/s/v,work-fort=/s/wf,/s/default"},
		{"/s/token", "/s/token"}, // only a default
		{"acme=/s/../s/a", "acme=/s/a"},
		{" , ", ""},
		{"acme=/s/a,\n  /s/default\n", "acme=/s/a,/s/default"}, // a YAML block, wrapped after the comma
	} {
		f, err := ParseUpstreamTokenFiles(tc.raw)
		if err != nil || f.String() != tc.want {
			t.Errorf("%q = %q, %v, want %q", tc.raw, f, err, tc.want)
			continue
		}
		if again, err := ParseUpstreamTokenFiles(f.String()); err != nil || again.String() != tc.want {
			t.Errorf("round trip of %q = %q, %v", tc.want, again, err)
		}
	}

	for _, bad := range []string{"/a,/b", "=/a", "Work-Fort=", "a/b=/x", "kazw=/a,KazW=/b", "a=/x\nb=/y", "a=/x\r/y", "a=/x\x00", "token", "acme=token"} {
		if _, err := ParseUpstreamTokenFiles(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestUpstreamTokenFilesFor(t *testing.T) {
	f := UpstreamTokenFiles{Default: "/d", Owners: map[string]string{"acme": "/a"}}
	if f.For("ACME") != "/a" || f.For("other") != "/d" || (UpstreamTokenFiles{}).For("acme") != "" {
		t.Error("wrong token file")
	}
}
