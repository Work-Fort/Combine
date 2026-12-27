package utils

import (
	"fmt"
	"unicode"

	"github.com/charmbracelet/x/ansi"

	"github.com/Work-Fort/Combine/internal/domain"
)

// SanitizeRepo returns a sanitized version of the given repository name.
func SanitizeRepo(repo string) string { return domain.CleanRepoName(Sanitize(repo)) }

// Sanitize strips ANSI escape codes from the given string.
func Sanitize(s string) string {
	return ansi.Strip(s)
}

// ValidateUsername returns an error if any of the given usernames are invalid.
func ValidateUsername(username string) error {
	if username == "" {
		return fmt.Errorf("username cannot be empty")
	}

	if !unicode.IsLetter(rune(username[0])) {
		return fmt.Errorf("username must start with a letter")
	}

	for _, r := range username {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' {
			return fmt.Errorf("username can only contain letters, numbers, and hyphens")
		}
	}

	return nil
}

// ValidateRepo returns a *domain.InvalidRepoNameError if the given repository
// name is invalid.
func ValidateRepo(repo string) error { return domain.ValidateRepoName(repo) }
