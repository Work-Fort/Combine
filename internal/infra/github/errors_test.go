package github

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestStatusErrorsAreNeutral(t *testing.T) {
	for status, want := range map[int]domain.ForgeRefusal{
		401: domain.ForgeRefusedToken, 403: domain.ForgeRefusedAccess, 404: domain.ForgeRefusedMissing,
		410: domain.ForgeRefusedMissing, 422: domain.ForgeRefusedInvalid, 418: "", 503: "",
	} {
		err := fmt.Errorf("wrapped: %w", &StatusError{Status: status})
		var refused *domain.ForgeRefusedError
		if errors.As(err, &refused) != (want != "") || refused != nil && refused.Reason != want {
			t.Errorf("%d = %+v, want %q", status, refused, want)
		}
		var unavailable *domain.ForgeUnavailableError
		if errors.As(err, &unavailable) != (status >= 500) {
			t.Errorf("%d: unavailable = %+v", status, unavailable)
		}
	}
}
