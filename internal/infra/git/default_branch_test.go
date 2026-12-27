package git

import (
	"context"
	"errors"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestEnsureDefaultBranchEmpty(t *testing.T) {
	tmp := t.TempDir()
	r, err := Init(tmp, false)
	if err != nil {
		t.Fatal(err)
	}

	if err := EnsureDefaultBranch(context.TODO(), r.Path); !errors.Is(err, domain.ErrNoBranches) {
		t.Errorf("EnsureDefaultBranch(%q) => %v, want ErrNoBranches", tmp, err)
	}
}
