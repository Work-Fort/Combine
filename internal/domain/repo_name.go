package domain

import (
	"path"
	"strings"
	"unicode"
)

// CleanRepoName returns the form of a repository name that is stored.
func CleanRepoName(name string) string {
	// An absolute path is needed to clean it correctly, and path instead of filepath
	// because names don't depend on the OS.
	name = path.Clean("/" + strings.TrimPrefix(name, "/"))
	return strings.TrimSuffix(name, ".git")[1:]
}

// StagingName is the directory between the repositories that has content nobody may
// reach yet. No repository can have this name.
const StagingName = ".provisioning"

// ValidateRepoName returns an *InvalidRepoNameError if the name is invalid.
func ValidateRepoName(name string) error {
	if name == "" {
		return &InvalidRepoNameError{Reason: "repo cannot be empty"}
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.' && r != '/' {
			return &InvalidRepoNameError{Reason: "repo can only contain letters, numbers, hyphens, underscores, periods, and slashes"}
		}
	}
	// Repositories are stored in "<name>.git", so this would be inside another one.
	for part := range strings.SplitSeq(name, "/") {
		if strings.HasSuffix(strings.ToLower(part), ".git") {
			return &InvalidRepoNameError{Reason: "no part of a repo name can end in .git"}
		}
		if strings.EqualFold(part, StagingName) {
			return &InvalidRepoNameError{Reason: "no part of a repo name can be " + StagingName}
		}
	}
	return nil
}
