package objectgit

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// validRev rejects what Git can't get as an argument, like the local adapter does.
func validRev(rev string) bool {
	return rev != "" && len(rev) <= 1024 && !strings.HasPrefix(rev, "-") && !strings.ContainsAny(rev, "\x00\n\r")
}

// revision is a name of a commit whose refs were looked up, before any pack is.
type revision struct {
	id    OID
	known bool
	// digits are the start of an ID, if there is no such ref.
	digits string
	steps  []revStep
}

// revStep is what follows a name, such as ~2.
type revStep struct {
	kind  byte   // '~', '^', or '{' for a type
	n     int    // for the first two
	wants string // for a type
}

// parseRevision understands the names of refs and objects, with any of ~n, ^n and ^{type}
// behind them. It doesn't know logs of refs, messages and paths, and no ranges.
func (r *Repository) parseRevision(ctx context.Context, rev string) (*revision, error) {
	if !validRev(rev) || strings.Contains(rev, ":") || strings.Contains(rev, "@{") || strings.Contains(rev, "..") {
		return nil, domain.ErrRevisionNotExist
	}
	name, rest := rev, ""
	if i := strings.IndexAny(rev, "~^"); i >= 0 {
		name, rest = rev[:i], rev[i:]
	}
	out := &revision{}
	for rest != "" {
		step := revStep{kind: rest[0], n: 1}
		rest = rest[1:]
		if step.kind == '^' && strings.HasPrefix(rest, "{") {
			wants, after, ok := strings.Cut(rest[1:], "}")
			switch wants {
			case "", "commit", "tree", "blob", "tag", "object":
			default:
				ok = false
			}
			if !ok {
				return nil, domain.ErrRevisionNotExist
			}
			step.kind, step.wants, rest = '{', wants, after
		} else {
			digits := rest[:len(rest)-len(strings.TrimLeft(rest, "0123456789"))]
			if rest = rest[len(digits):]; digits != "" {
				n, err := strconv.ParseUint(digits, 10, 31)
				if err != nil {
					return nil, domain.ErrRevisionNotExist
				}
				step.n = int(n)
			} else if rest != "" && rest[0] != '~' && rest[0] != '^' {
				return nil, domain.ErrRevisionNotExist
			}
		}
		out.steps = append(out.steps, step)
	}

	if out.id, out.known = ParseOID(name); out.known {
		return out, nil
	}
	id, err := r.findRef(ctx, name)
	switch {
	case err == nil:
		out.id, out.known = ParseOID(id)
	case !errors.Is(err, domain.ErrReferenceNotExist):
		return nil, err
	}
	if !out.known {
		if len(name) < 4 || len(name) >= len(domain.ZeroOID) || strings.Trim(name, "0123456789abcdefABCDEF") != "" {
			return nil, domain.ErrRevisionNotExist
		}
		out.digits = strings.ToLower(name)
	}
	return out, nil
}

// findRef returns the object of a ref by the name that a user gives it.
func (r *Repository) findRef(ctx context.Context, name string) (string, error) {
	if name == "HEAD" || name == "@" {
		s, err := r.state(ctx)
		if err != nil {
			return "", err
		}
		return r.refID(ctx, s.HeadTarget)
	}
	for _, full := range []string{
		name, "refs/" + name, "refs/tags/" + name, "refs/heads/" + name, "refs/remotes/" + name, "refs/remotes/" + name + "/HEAD",
	} {
		if !domain.ValidGitRefName(full) {
			continue
		}
		if id, err := r.refID(ctx, full); !errors.Is(err, domain.ErrReferenceNotExist) {
			return id, err
		}
	}
	return "", domain.ErrReferenceNotExist
}

// object returns the object that a revision names.
func (o *objects) object(rev *revision) (OID, error) {
	id := rev.id
	if !rev.known {
		var err error
		if id, err = o.byDigits(rev.digits); err != nil {
			return id, err
		}
	}
	for _, step := range rev.steps {
		if step.kind == '{' {
			to, t, err := o.peel(id)
			if missing(err) {
				return id, domain.ErrRevisionNotExist
			}
			if err != nil {
				return id, err
			}
			switch step.wants {
			case "":
				id = to
			case "object":
			case "tag":
				if to == id {
					return id, domain.ErrRevisionNotExist
				}
			case "tree":
				if id, err = o.topTree(to); err != nil {
					return id, err
				}
			default:
				if t.String() != step.wants {
					return id, domain.ErrRevisionNotExist
				}
				id = to
			}
			continue
		}
		n, err := o.commit(id)
		if err != nil {
			return id, err
		}
		id = n.id
		if step.kind == '^' {
			if step.n > len(n.parents) {
				return id, domain.ErrRevisionNotExist
			}
			if step.n > 0 {
				id = n.parents[step.n-1]
			}
			continue
		}
		for range step.n {
			if len(n.parents) == 0 {
				return id, domain.ErrRevisionNotExist
			}
			id = n.parents[0]
			if n, err = o.commit(id); err != nil {
				return id, err
			}
		}
	}
	return id, nil
}

// byDigits returns the object whose ID starts with some digits. If there are several, only
// one that stands for a commit counts.
func (o *objects) byDigits(digits string) (OID, error) {
	found, err := o.withPrefix(digits, 1000)
	if err != nil {
		return OID{}, err
	}
	if len(found) > 1 {
		commits := found[:0]
		for _, id := range found {
			_, t, err := o.peel(id)
			if err != nil {
				return OID{}, err
			}
			if t == Commit {
				commits = append(commits, id)
			}
		}
		found = commits
	}
	if len(found) != 1 {
		return OID{}, domain.ErrRevisionNotExist
	}
	return found[0], nil
}

// commit returns the commit that an object stands for, or domain.ErrRevisionNotExist.
func (o *objects) commit(id OID) (*node, error) {
	id, t, err := o.peel(id)
	if missing(err) || err == nil && t != Commit {
		return nil, domain.ErrRevisionNotExist
	}
	if err != nil {
		return nil, err
	}
	return o.node(id)
}

// topTree returns the tree that an object stands for, or domain.ErrRevisionNotExist.
func (o *objects) topTree(id OID) (OID, error) {
	id, t, err := o.peel(id)
	switch {
	case missing(err) || err == nil && t != Commit && t != Tree:
		return id, domain.ErrRevisionNotExist
	case err != nil || t == Tree:
		return id, err
	}
	n, err := o.node(id)
	if err != nil {
		return id, err
	}
	return n.tree, nil
}
