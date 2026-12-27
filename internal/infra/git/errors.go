package git

import (
	"errors"
)

// ErrNotAGitRepository is returned when the given path is not a Git repository.
var ErrNotAGitRepository = errors.New("not a git repository")
