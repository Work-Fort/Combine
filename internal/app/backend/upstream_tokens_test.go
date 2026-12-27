package backend

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/network"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/internal/infra/tokenfile"
	"github.com/Work-Fort/Combine/tests/testports"
)

// tokenFileSettings returns settings with files saved as the token files, all in
// dir.
func tokenFileSettings(t *testing.T, st domain.Store, dir, files string) *settings.Service {
	t.Helper()
	s := settings.New(st, nil, log.New(io.Discard)).WithUpstreamTokenDir(dir, tokenfile.Reader{})
	if err := s.Set(t.Context(), domain.SettingActor{Name: "kazw"}, map[string]string{domain.SettingUpstreamTokenFiles: files}); err != nil {
		t.Fatal(err)
	}
	return s
}

func openTokenStore(t *testing.T) domain.Store {
	t.Helper()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

var githubConn = &upstreamConn{net: &network.Snapshot{}, host: "github.com", scheme: "https"}

func TestUpstreamGitEnv_MultiOrgTokenRouting(t *testing.T) {
	t.Setenv("COMBINE_UPSTREAM_TOKEN", "")
	dir := t.TempDir()
	write := func(name, tok string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(tok+"\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}
	workFort := write("work-fort", "tok-work-fort")
	kazatronics := write("kazatronics", "tok-kazatronics")
	kazw := write("kazw", "tok-kazw")
	voidable := write("voidableui", "tok-voidableui")
	def := write("default", "tok-default")

	st := openTokenStore(t)
	d := &Backend{cfg: BackendConfig{
		Settings: tokenFileSettings(t, st, dir, "Work-Fort="+workFort+",Kazatronics="+kazatronics+
			",kazw="+kazw+",VoidableUI="+voidable+","+def),
		UpstreamAllowedHosts: []string{"github.com"}, Ports: testports.New(t.TempDir()),
	}}

	cases := []struct{ url, want string }{
		{"https://github.com/Work-Fort/Combine.git", "tok-work-fort"},
		{"https://github.com/work-fort/flow", "tok-work-fort"},
		{"https://github.com/Kazatronics/showrunner.git", "tok-kazatronics"},
		{"https://github.com/KazW/dotfiles", "tok-kazw"},
		{"https://github.com/VoidableUI/voidable.git", "tok-voidableui"},
		{"https://github.com/someone-else/repo.git", "tok-default"},
	}
	for _, tc := range cases {
		up, err := d.gitUpstream(t.Context(), tc.url, githubConn)
		if err != nil {
			t.Fatalf("%s: gitUpstream: %v", tc.url, err)
		}
		if got := up.Token; got != tc.want {
			t.Fatalf("%s: token=%q, want %q", tc.url, got, tc.want)
		}
	}

	// Rotation: the owner file is re-read on every call.
	write("kazw", "tok-kazw-rotated")
	up, err := d.gitUpstream(t.Context(), "https://github.com/KazW/dotfiles", githubConn)
	if err != nil {
		t.Fatalf("gitUpstream after rotation: %v", err)
	}
	if got := up.Token; got != "tok-kazw-rotated" {
		t.Fatalf("rotated token=%q", got)
	}

	// A configured owner whose file is missing errors instead of falling
	// back to another org's (default) token.
	if err := os.Remove(voidable); err != nil {
		t.Fatal(err)
	}
	if _, err := d.gitUpstream(t.Context(), "https://github.com/VoidableUI/voidable.git", githubConn); err == nil {
		t.Fatal("expected error for missing owner token file")
	}
}

func TestUpstreamGitEnv_OrgTokensWithoutDefault(t *testing.T) {
	t.Setenv("COMBINE_UPSTREAM_TOKEN", "")
	p := filepath.Join(t.TempDir(), "wf")
	if err := os.WriteFile(p, []byte("tok-wf"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Backend{cfg: BackendConfig{
		Settings:             tokenFileSettings(t, openTokenStore(t), filepath.Dir(p), "work-fort="+p),
		UpstreamAllowedHosts: []string{"github.com"}, Ports: testports.New(t.TempDir()),
	}}
	up, err := d.gitUpstream(t.Context(), "https://github.com/other/repo", githubConn)
	if err != nil {
		t.Fatalf("gitUpstream: %v", err)
	}
	if got := up.Token; got != "" {
		t.Fatalf("unmapped owner should get no token, got %q", got)
	}
}

// Changing the registry in the database applies to the next use of a token.
func TestUpstreamGitEnv_RegistryChangesAtRuntime(t *testing.T) {
	t.Setenv("COMBINE_UPSTREAM_TOKEN", "")
	ctx := t.Context()
	dir := t.TempDir()
	one, two := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	for _, p := range []string{one, two} {
		if err := os.WriteFile(p, []byte("tok-"+filepath.Base(p)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	st := openTokenStore(t)
	d := &Backend{cfg: BackendConfig{
		Settings:             tokenFileSettings(t, st, dir, one),
		UpstreamAllowedHosts: []string{"github.com"}, Ports: testports.New(t.TempDir()),
	}}
	expect := func(want string) {
		t.Helper()
		up, err := d.gitUpstream(ctx, "https://github.com/Acme/repo", githubConn)
		if err != nil {
			t.Fatal(err)
		}
		if got := up.Token; got != want {
			t.Fatalf("token = %q, want %q", got, want)
		}
	}
	set := func(value string) {
		t.Helper()
		if err := d.Settings().Set(ctx, domain.SettingActor{Name: "kazw"}, map[string]string{domain.SettingUpstreamTokenFiles: value}); err != nil {
			t.Fatal(err)
		}
	}
	expect("tok-one")
	set("Acme=" + two + "," + one)
	expect("tok-two")
	set("")
	expect("")

	// An unusable registry fails instead of using no token.
	if err := st.SetSetting(ctx, domain.SettingUpstreamTokenFiles, "acme=relative"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.gitUpstream(ctx, "https://github.com/Acme/repo", githubConn); err == nil {
		t.Fatal("used an invalid registry")
	}
}
