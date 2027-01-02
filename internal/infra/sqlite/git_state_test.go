package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestGitState(t *testing.T) { storetest.GitState(t, mustOpen(t)) }
