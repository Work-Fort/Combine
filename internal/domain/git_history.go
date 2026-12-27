package domain

import "time"

// GitHistory is the port to what webhooks tell about a repository.
type GitHistory interface {
	// HeadBranch returns the branch that HEAD points to, or "" if it has no commit.
	HeadBranch(repo string) (string, error)
	// LastCommits returns at most limit commits of a revision or range, newest
	// first.
	LastCommits(repo, rev string, limit int) ([]Commit, error)
}

// Commit is a commit with everything that webhooks tell about it.
type Commit struct {
	ID, Title, Message string
	Author, Committer  Signature
}

// Signature says who made something in Git, and when.
type Signature struct {
	Name, Email string
	When        time.Time
}
