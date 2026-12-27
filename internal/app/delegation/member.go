package delegation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"charm.land/log/v2"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Member requires that a person is in a team now, and that the project, if there is
// one, belongs to the team. It asks Hive once if the copy here says something else.
// The code is DELEGATION_DENIED only if that is certain, and UNAVAILABLE if nobody
// can say.
func (g *Gate) Member(ctx context.Context, who domain.Principal, teamID, projectID string) *Error {
	if g == nil || g.cfg.Policies == nil {
		return denied("this server has no teams")
	}
	if member(g.cfg.Policies.Latest(ctx), who, teamID, projectID) == nil {
		return nil
	}
	rules, err := g.refresh(ctx)
	if err != nil {
		log.FromContext(ctx).Warn("cannot refresh the teams from Hive", "err", err)
	}
	return member(rules, who, teamID, projectID)
}

// MemberNow is Member without asking Hive.
func (g *Gate) MemberNow(ctx context.Context, who domain.Principal, teamID, projectID string) *Error {
	if g == nil || g.cfg.Policies == nil {
		return unavailable("This server has no teams.", "no policies")
	}
	return member(g.cfg.Policies.Latest(ctx), who, teamID, projectID)
}

// Refresh asks Hive for its teams.
func (g *Gate) Refresh(ctx context.Context) error {
	if g == nil || g.cfg.Policies == nil {
		return nil
	}
	_, err := g.refresh(ctx)
	return err
}

func member(rules domain.Rules, who domain.Principal, teamID, projectID string) *Error {
	person, _ := rules.Kinds(who.ID)
	switch {
	case !rules.HasTeam(teamID) && !person:
		// It has no teams now, or knows neither of them.
		return unavailable("Combine doesn't know this team yet. Try again.", "team missing in the directory")
	case !rules.HasMember(teamID, who):
		return denied("the person is not in the team")
	case projectID == "":
		return nil
	case !rules.HasProject(projectID):
		return unavailable("Combine doesn't know this project yet. Try again.", "project missing in the directory")
	case rules.Owner(projectID).TeamID != teamID:
		return denied("the project belongs to another team")
	}
	return nil
}

// RequestHash returns the hash of a request without the fields named in without:
// its key and its secrets.
func RequestHash(req proto.Message, without ...string) (string, error) {
	m := proto.Clone(req).ProtoReflect()
	for _, name := range without {
		m.Clear(m.Descriptor().Fields().ByTextName(name))
	}
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(m.Interface())
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
