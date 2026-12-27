package domain

import (
	"errors"
	"slices"
	"strings"
)

// Causes of a MergeCeilingError that go away by themselves or with a review.
var (
	ErrReviewNeeded = errors.New("a review of this commit is missing")
	ErrChecksNeeded = errors.New("the checks of this commit have not passed")
)

// ErrTargetChanged means that a pull request goes into another branch than the one that
// somebody confirmed.
var ErrTargetChanged = errors.New("the pull request has another target branch now")

// ReviewVerdict is a review that approves a commit or asks for changes to it.
type ReviewVerdict struct {
	By       string
	Approved bool
	HeadSHA  string
}

// CheckReviewed returns a MergeCeilingError unless somebody other than the author
// approved exactly the commit head. verdicts are oldest first, and only the latest of
// each reviewer counts. If one asks for changes to head, it isn't approved, whatever
// others say.
func CheckReviewed(verdicts []ReviewVerdict, author, head string) error {
	refused := &MergeCeilingError{Reason: "The merge policy needs a review that approves exactly this commit, by somebody other than the author.", Cause: ErrReviewNeeded}
	if head == "" {
		return refused
	}
	if err := CheckNoChangesRequested(verdicts, head); err != nil {
		return err
	}
	for _, v := range latestVerdicts(verdicts) {
		if v.Approved && v.By != "" && !strings.EqualFold(v.By, author) && strings.EqualFold(v.HeadSHA, head) {
			return nil
		}
	}
	return refused
}

// CheckNoChangesRequested returns a MergeCeilingError if the latest review of somebody
// asks for changes to the commit head.
func CheckNoChangesRequested(verdicts []ReviewVerdict, head string) error {
	for _, v := range latestVerdicts(verdicts) {
		if !v.Approved && strings.EqualFold(v.HeadSHA, head) {
			return &MergeCeilingError{Reason: "A review asks for changes to this commit.", Cause: ErrReviewNeeded}
		}
	}
	return nil
}

func latestVerdicts(verdicts []ReviewVerdict) map[string]ReviewVerdict {
	latest := make(map[string]ReviewVerdict)
	for _, v := range verdicts {
		latest[strings.ToLower(v.By)] = v
	}
	return latest
}

// RequiredChecks returns the names of the checks that the rules of a forge want for a
// branch, sorted.
func RequiredChecks(rules []ForgeBranchRule, branch, defaultBranch string) []string {
	var out []string
	for _, r := range rules {
		if r.RequiredStatusChecks != nil && ruleMatches(r.Targets, branch, defaultBranch) {
			out = append(out, *r.RequiredStatusChecks...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// CheckChecks returns a MergeCeilingError unless all required checks passed. Without
// any required one, every check that the commit has must have passed: having none is
// fine then. If known is false, the required ones could not be read, and at least one
// check must have passed.
func CheckChecks(checks []ForgeCheck, required []string, known bool) error {
	refused := func(what string) error {
		return &MergeCeilingError{Reason: what, Cause: ErrChecksNeeded}
	}
	passed := func(c ForgeCheck) bool {
		return c.State == ForgeCheckSuccess || c.State == "neutral" || c.State == "skipped"
	}
	for _, name := range required {
		found := false
		for _, c := range checks {
			if c.Name != name {
				continue
			}
			if !passed(c) {
				return refused("The required check " + name + " has not passed for this commit.")
			}
			found = true
		}
		if !found {
			return refused("The required check " + name + " is missing for this commit.")
		}
	}
	if len(required) > 0 {
		return nil
	}
	for _, c := range checks {
		if !passed(c) {
			return refused("The check " + c.Name + " has not passed for this commit.")
		}
	}
	if !known && len(checks) == 0 {
		return refused("Combine can't read which checks this branch needs, and the commit has none.")
	}
	return nil
}
