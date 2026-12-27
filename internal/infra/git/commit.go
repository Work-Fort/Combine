package git

import (
	"github.com/aymanbagabas/git-module"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Commit is a wrapper around git.Commit with helper methods.
type Commit = git.Commit

// Commits is a list of commits.
type Commits []*Commit

// Len implements sort.Interface.
func (cl Commits) Len() int { return len(cl) }

// Swap implements sort.Interface.
func (cl Commits) Swap(i, j int) { cl[i], cl[j] = cl[j], cl[i] }

// Less implements sort.Interface.
func (cl Commits) Less(i, j int) bool {
	return cl[i].Author.When.After(cl[j].Author.When)
}

func commitInfo(c *Commit) domain.CommitInfo {
	info := domain.CommitInfo{
		SHA: c.ID.String(), ShortSHA: c.ID.String()[:7], Message: c.Message,
		Author: c.Author.Name, AuthorEmail: c.Author.Email, Date: c.Author.When,
	}
	for i := range c.ParentsCount() {
		if id, err := c.ParentID(i); err == nil {
			info.Parents = append(info.Parents, id.String())
		}
	}
	return info
}
