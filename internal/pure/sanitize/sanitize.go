// Package sanitize removes terminal escape codes from what users enter.
package sanitize

import (
	"github.com/charmbracelet/x/ansi"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Repo returns the form of a repository name that is stored, without ANSI escape
// codes. It may still be invalid; see domain.ValidateRepo.
func Repo(name string) string { return domain.CleanRepoName(Text(name)) }

// Text strips ANSI escape codes from the given string.
func Text(s string) string { return ansi.Strip(s) }
