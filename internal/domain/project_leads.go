package domain

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// ProjectLeadDirectory asks Hive who the Leads of projects are.
type ProjectLeadDirectory interface {
	// CurrentProjectLeads asks Hive at this moment. It never answers from a copy
	// that Hive has not just confirmed: if Hive can't be asked, it returns
	// ErrProjectLeadsUnavailable. Ask again for every use of the right, also when
	// queued work runs, and keep no answer for later.
	CurrentProjectLeads(ctx context.Context) (ProjectLeads, error)
}

var (
	// ErrProjectLeadsUnavailable means that nobody can say now who is a Lead. It is
	// neither yes nor no: refuse, and let the caller try again.
	ErrProjectLeadsUnavailable = errors.New("cannot check with Hive who is a Lead of the project; try again later")
	// ErrNotProjectLead means that Hive says that the caller is not a Lead of the
	// project, or that the caller can't be one.
	ErrNotProjectLead = errors.New("not a Lead of the project")
)

// ProjectLeads has the Leads of each project at one moment.
type ProjectLeads struct {
	agents map[string][]string // by project ID
	teams  map[string]string   // the ID of the team that owns a project, by project ID
}

// NewProjectLeads returns the Leads in teams. A project that several teams list
// has no owner, so it has no Leads either. An agent that isn't in the team of the
// project is no Lead, whatever Hive lists.
func NewProjectLeads(teams []Team) ProjectLeads {
	l := ProjectLeads{agents: map[string][]string{}, teams: map[string]string{}}
	owner := map[string]int{}
	for i, t := range teams {
		for _, p := range t.Projects {
			if first, listed := owner[p.ID]; listed && first != i {
				l.agents[p.ID], l.teams[p.ID] = nil, ""
				continue
			}
			owner[p.ID], l.teams[p.ID] = i, t.ID
			for _, id := range p.LeadAgentIDs {
				if t.hasAgent(id) {
					l.agents[p.ID] = append(l.agents[p.ID], id)
				}
			}
		}
	}
	return l
}

func (t Team) hasAgent(id string) bool {
	who := Principal{Kind: PrincipalAgent, ID: id}
	return slices.ContainsFunc(t.Members, func(m TeamMember) bool { return m.Principal == who })
}

// Has reports whether who is a Lead of exactly the project with this ID. Only an
// agent can be one, by its ID in Hive.
func (l ProjectLeads) Has(who Principal, projectID string) bool {
	return who.Kind == PrincipalAgent && who.ID != "" && projectID != "" && slices.Contains(l.agents[projectID], who.ID)
}

// HasIn is Has for a project that belongs to exactly the team with this ID.
func (l ProjectLeads) HasIn(who Principal, teamID, projectID string) bool {
	return teamID != "" && l.teams[projectID] == teamID && l.Has(who, projectID)
}

// CheckProjectLead asks Hive whether who is a Lead of exactly the project with
// this ID now. who must come from a verified credential, never from what a request
// says. It returns nil if so, ErrNotProjectLead if not, and
// ErrProjectLeadsUnavailable if Hive can't be asked. Without a Hive (a nil dir)
// nobody is a Lead.
func CheckProjectLead(ctx context.Context, dir ProjectLeadDirectory, who Principal, projectID string) error {
	return checkLead(ctx, dir, who, projectID, func(l ProjectLeads) bool { return l.Has(who, projectID) })
}

// CheckTeamProjectLead is CheckProjectLead for a project that must also belong to
// exactly the team with this ID now.
func CheckTeamProjectLead(ctx context.Context, dir ProjectLeadDirectory, who Principal, teamID, projectID string) error {
	return checkLead(ctx, dir, who, projectID, func(l ProjectLeads) bool { return l.HasIn(who, teamID, projectID) })
}

func checkLead(ctx context.Context, dir ProjectLeadDirectory, who Principal, projectID string, is func(ProjectLeads) bool) error {
	if dir == nil || who.Kind != PrincipalAgent || who.ID == "" || projectID == "" {
		return ErrNotProjectLead
	}
	leads, err := dir.CurrentProjectLeads(ctx)
	switch {
	case errors.Is(err, ErrProjectLeadsUnavailable):
		return err
	case err != nil:
		return fmt.Errorf("%w: %w", ErrProjectLeadsUnavailable, err)
	case !is(leads):
		return ErrNotProjectLead
	}
	return nil
}

// QueuedFailure says what becomes of queued work whose check failed when it ran.
type QueuedFailure int

const (
	// QueuedFailureOther is not about a Lead.
	QueuedFailureOther QueuedFailure = iota
	// QueuedFailureUnavailable can be retried, with a new check:
	// PROVISIONING_STEP_STATE_FAILED_RETRYABLE with UNAVAILABLE.
	QueuedFailureUnavailable
	// QueuedFailureConsentMissing is final:
	// PROVISIONING_STEP_STATE_FAILED_PERMANENT with CONSENT_MISSING.
	QueuedFailureConsentMissing
)

// QueuedLeadFailure classifies an error of CheckProjectLead, or of a merge ceiling
// that asked it, for work that was queued.
func QueuedLeadFailure(err error) QueuedFailure {
	switch {
	case errors.Is(err, ErrProjectLeadsUnavailable):
		return QueuedFailureUnavailable
	case errors.Is(err, ErrNotProjectLead):
		return QueuedFailureConsentMissing
	}
	return QueuedFailureOther
}
