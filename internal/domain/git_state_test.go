package domain

import (
	"os/exec"
	"testing"
)

func TestValidGitRefName(t *testing.T) {
	for _, name := range []string{
		"refs/heads/main", "refs/heads/a/b", "refs/tags/v1.0", "refs/heads/ü", "refs/heads/a@b", "refs/heads/-a", "refs/x",
		"refs/heads/", "refs//a", "refs/heads/.a", "refs/heads/a.", "refs/heads/a..b", "refs/heads/a.lock", "refs/a.lock/b", "refs/heads/a b",
		"refs/heads/a~", "refs/heads/a^", "refs/heads/a:", "refs/heads/a?", "refs/heads/a*", "refs/heads/a[", `refs/heads/a\b`, "refs/heads/a@{b",
		"refs/heads/a\x01", "refs/heads/a\x7f", "refs/heads/a\n",
	} {
		want := exec.CommandContext(t.Context(), "git", "check-ref-format", name).Run() == nil
		if got := ValidGitRefName(name); got != want {
			t.Errorf("%q: %v; Git says %v", name, got, want)
		}
	}
	for _, name := range []string{"", "HEAD", "refs", "refs/", "main", "/refs/heads/a"} {
		if ValidGitRefName(name) {
			t.Errorf("%q is no full name", name)
		}
	}
}

func TestIsPendingKey(t *testing.T) {
	for key, want := range map[string]bool{"pending/a": true, "f/pending/a": true, "pending": true, "f/pending-a/b": false, "f/git/1/1/a.pack": false} {
		if got := IsPendingKey(key); got != want {
			t.Errorf("%s: %v", key, got)
		}
	}
}
