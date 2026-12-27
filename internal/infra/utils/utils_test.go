package utils

import (
	"errors"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestValidateRepo(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		for _, repo := range []string{
			"lower",
			"Upper",
			"with-dash",
			"with/slash",
			"withnumb3r5",
			"with.dot",
			"with_underline",
		} {
			t.Run(repo, func(t *testing.T) {
				if err := ValidateRepo(repo); err != nil {
					t.Errorf("expected no error, got %v", err)
				}
			})
		}
	})
	t.Run("invalid", func(t *testing.T) {
		for _, repo := range []string{
			"with$",
			"with@",
			"with!",
			"app.git",
			"app.git/refs/heads/x",
			"app.GIT/x",
		} {
			t.Run(repo, func(t *testing.T) {
				var invalid *domain.InvalidRepoNameError
				if err := ValidateRepo(repo); !errors.As(err, &invalid) {
					t.Errorf("expected an InvalidRepoNameError, got %v", err)
				}
			})
		}
	})
}

func TestSanitizeRepo(t *testing.T) {
	cases := []struct {
		in, out string
	}{
		{"lower", "lower"},
		{"Upper", "Upper"},
		{"with/slash", "with/slash"},
		{"with.dot", "with.dot"},
		{"/with_forward_slash", "with_forward_slash"},
		{"withgitsuffix.git", "withgitsuffix"},
	}
	for _, c := range cases {
		t.Run(c.in, func(t *testing.T) {
			if got := SanitizeRepo(c.in); got != c.out {
				t.Errorf("expected %q, got %q", c.out, got)
			}
		})
	}
}
