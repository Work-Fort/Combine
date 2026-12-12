package web

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	gitpkg "github.com/Work-Fort/Combine/internal/infra/git"
)

func TestMergePullRequestError_Mapping(t *testing.T) {
	status, msg := mergePullRequestError(fmt.Errorf("%w: stale ref", gitpkg.ErrRefConflict))
	if status != http.StatusConflict {
		t.Fatalf("status=%d, want %d (%s)", status, http.StatusConflict, msg)
	}

	status, msg = mergePullRequestError(errors.New("boom"))
	if status != http.StatusInternalServerError {
		t.Fatalf("status=%d, want %d (%s)", status, http.StatusInternalServerError, msg)
	}
}
