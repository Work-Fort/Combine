package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestStoreReviewState(t *testing.T) {
	storetest.ReviewState(t, mustOpen(t))
}
