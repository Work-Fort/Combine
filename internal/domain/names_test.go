package domain

import (
	"errors"
	"testing"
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
			"with\x1b[31mcolor",
			"with\u009b31mcolor",
			"with\x07bell",
			"with\nnewline",
		} {
			t.Run(repo, func(t *testing.T) {
				var invalid *InvalidRepoNameError
				if err := ValidateRepo(repo); !errors.As(err, &invalid) {
					t.Errorf("expected an InvalidRepoNameError, got %v", err)
				}
			})
		}
	})
}
