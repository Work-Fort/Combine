package backend

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/app/network"
)

func authHeaderToken(t *testing.T, env []string) string {
	t.Helper()
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GIT_CONFIG_VALUE_0=Authorization: Basic "); ok {
			raw, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				t.Fatalf("decode auth header: %v", err)
			}
			return strings.TrimPrefix(string(raw), "x-access-token:")
		}
	}
	return ""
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

	d := &Backend{cfg: BackendConfig{
		UpstreamTokenFile: def,
		UpstreamOrgTokens: map[string]string{
			"work-fort":   workFort,
			"kazatronics": kazatronics,
			"kazw":        kazw,
			"voidableui":  voidable,
		},
		UpstreamAllowedHosts: []string{"github.com"},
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
		env, err := d.upstreamGitEnv(nil, tc.url, githubConn)
		if err != nil {
			t.Fatalf("%s: upstreamGitEnv: %v", tc.url, err)
		}
		if got := authHeaderToken(t, env); got != tc.want {
			t.Fatalf("%s: token=%q, want %q", tc.url, got, tc.want)
		}
	}

	// Rotation: the owner file is re-read on every call.
	write("kazw", "tok-kazw-rotated")
	env, err := d.upstreamGitEnv(nil, "https://github.com/KazW/dotfiles", githubConn)
	if err != nil {
		t.Fatalf("upstreamGitEnv after rotation: %v", err)
	}
	if got := authHeaderToken(t, env); got != "tok-kazw-rotated" {
		t.Fatalf("rotated token=%q", got)
	}

	// A configured owner whose file is missing errors instead of falling
	// back to another org's (default) token.
	if err := os.Remove(voidable); err != nil {
		t.Fatal(err)
	}
	if _, err := d.upstreamGitEnv(nil, "https://github.com/VoidableUI/voidable.git", githubConn); err == nil {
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
		UpstreamOrgTokens:    map[string]string{"work-fort": p},
		UpstreamAllowedHosts: []string{"github.com"},
	}}
	env, err := d.upstreamGitEnv(nil, "https://github.com/other/repo", githubConn)
	if err != nil {
		t.Fatalf("upstreamGitEnv: %v", err)
	}
	if got := authHeaderToken(t, env); got != "" {
		t.Fatalf("unmapped owner should get no token, got %q", got)
	}
}
