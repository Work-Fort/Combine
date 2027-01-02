package git

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// readTimeout bounds reads that get no context from their caller.
const readTimeout = time.Minute

var _ domain.GitHistory = (*Repositories)(nil)

// HeadBranch implements domain.GitHistory.
func (s *Repositories) HeadBranch(repo string) (string, error) {
	r, err := Open(s.Path(repo))
	if err != nil {
		return "", err
	}
	ref, err := r.HEAD()
	if errors.Is(err, domain.ErrReferenceNotExist) {
		return "", nil // an empty repository
	}
	if err != nil {
		return "", err
	}
	return ref.Name().Short(), nil
}

// LastCommits implements domain.GitHistory.
func (s *Repositories) LastCommits(repo, rev string, limit int) ([]domain.Commit, error) {
	r, err := Open(s.Path(repo))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()
	commits, err := r.rawCommits(ctx, rev, limit)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Commit, len(commits))
	for i, c := range commits {
		title, _, _ := strings.Cut(c.message, "\n")
		out[i] = domain.Commit{
			ID: c.id, Title: title, Message: c.message, Author: c.author, Committer: c.committer,
		}
	}
	return out, nil
}

// rawCommit is a commit as Git stores it. The message keeps its last line break.
type rawCommit struct {
	id, message       string
	parents           []string
	author, committer domain.Signature
}

// rawCommits returns the commits of a revision or range, newest first. Only a limit
// above 0 counts.
func (r *Repository) rawCommits(ctx context.Context, rev string, limit int) ([]rawCommit, error) {
	args := []string{"rev-list"}
	if limit > 0 {
		args = append(args, "--max-count="+strconv.Itoa(limit))
	}
	ids, err := r.gitOutput(ctx, nil, append(args, "--end-of-options", rev, "--")...)
	if err != nil || ids == "" {
		return nil, err
	}

	cmd := internalCommand(ctx, r.Path, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(ids + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git cat-file: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return parseCommits(out)
}

// parseCommits reads the output of git cat-file --batch for commits.
func parseCommits(out []byte) ([]rawCommit, error) {
	var commits []rawCommit
	rd := bufio.NewReader(bytes.NewReader(out))
	for {
		head, err := rd.ReadString('\n')
		if errors.Is(err, io.EOF) && head == "" {
			return commits, nil
		}
		if err != nil {
			return nil, fmt.Errorf("git cat-file: %w", err)
		}
		f := strings.Fields(head) // ID, type and size
		if len(f) != 3 || f[1] != "commit" {
			return nil, fmt.Errorf("git cat-file: not a commit: %s", strings.TrimSpace(head))
		}
		size, err := strconv.Atoi(f[2])
		if err != nil || size < 0 || size > len(out) {
			return nil, fmt.Errorf("git cat-file: bad size of %s", f[0])
		}
		data := make([]byte, size+1) // a line break follows
		if _, err := io.ReadFull(rd, data); err != nil {
			return nil, fmt.Errorf("git cat-file: %w", err)
		}
		c, err := parseCommit(f[0], string(data[:size]))
		if err != nil {
			return nil, err
		}
		commits = append(commits, c)
	}
}

func parseCommit(id, data string) (rawCommit, error) {
	c := rawCommit{id: id}
	head, message, _ := strings.Cut(data, "\n\n")
	c.message = message
	for line := range strings.SplitSeq(head, "\n") {
		// The further lines of a long value, such as a signature, start with a space.
		key, value, _ := strings.Cut(line, " ")
		var err error
		switch key {
		case "parent":
			c.parents = append(c.parents, value)
		case "author":
			c.author, err = parseSignature(value)
		case "committer":
			c.committer, err = parseSignature(value)
		}
		if err != nil {
			return rawCommit{}, fmt.Errorf("%s of commit %s: %w", key, id, err)
		}
	}
	return c, nil
}

// parseSignature reads "name <email> seconds zone".
func parseSignature(s string) (domain.Signature, error) {
	name, rest, ok := strings.Cut(s, "<")
	email, when, ok2 := strings.Cut(rest, ">")
	if !ok || !ok2 {
		return domain.Signature{}, errors.New("no email address")
	}
	seconds, _, _ := strings.Cut(strings.TrimPrefix(when, " "), " ")
	n, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		return domain.Signature{}, fmt.Errorf("time: %w", err)
	}
	return domain.Signature{Name: strings.TrimSuffix(name, " "), Email: email, When: time.Unix(n, 0)}, nil
}
