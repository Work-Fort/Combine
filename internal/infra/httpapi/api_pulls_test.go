package web

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestMergePullRequestError_Mapping(t *testing.T) {
	status, msg := mergePullRequestError(fmt.Errorf("%w: stale ref", domain.ErrRefConflict))
	if status != http.StatusConflict {
		t.Fatalf("status=%d, want %d (%s)", status, http.StatusConflict, msg)
	}

	status, msg = mergePullRequestError(errors.New("boom"))
	if status != http.StatusInternalServerError {
		t.Fatalf("status=%d, want %d (%s)", status, http.StatusInternalServerError, msg)
	}
}
