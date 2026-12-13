package config

import "testing"

func TestParseUpstreamTokenFiles(t *testing.T) {
	def, orgs, err := ParseUpstreamTokenFiles("Work-Fort=/s/wf, Kazatronics=/s/kz,KazW=kazw.tok, VoidableUI=/s/v,/s/default", "/data")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if def != "/s/default" {
		t.Fatalf("default=%q", def)
	}
	want := map[string]string{"work-fort": "/s/wf", "kazatronics": "/s/kz", "kazw": "/data/kazw.tok", "voidableui": "/s/v"}
	if len(orgs) != len(want) {
		t.Fatalf("orgs=%v", orgs)
	}
	for k, v := range want {
		if orgs[k] != v {
			t.Fatalf("orgs[%s]=%q, want %q", k, orgs[k], v)
		}
	}

	// Round-trips through the Environ() serialisation.
	u := UpstreamConfig{TokenFile: def, OrgTokenFiles: orgs}
	def2, orgs2, err := ParseUpstreamTokenFiles(u.upstreamTokenFileValue(), "/data")
	if err != nil || def2 != def || len(orgs2) != len(orgs) {
		t.Fatalf("round trip: %q %v %v", def2, orgs2, err)
	}

	// Legacy single path keeps working.
	def, orgs, err = ParseUpstreamTokenFiles("token", "/data")
	if err != nil || def != "/data/token" || orgs != nil {
		t.Fatalf("legacy: %q %v %v", def, orgs, err)
	}

	for _, bad := range []string{"/a,/b", "=/a", "Work-Fort=", "a/b=/x", "kazw=/a,KazW=/b"} {
		if _, _, err := ParseUpstreamTokenFiles(bad, "/data"); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}
