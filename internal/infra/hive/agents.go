package hive

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	agentsPath = "/v1/agents/"
	agentWhat  = "agent"
)

// Agent asks Hive about one agent. An unknown one is domain.ErrNotFound. Nothing is
// kept: whoever acts for an agent needs what holds now.
func (c *Client) Agent(ctx context.Context, id string) (domain.HiveAgent, error) {
	if id == "" || id == "." || id == ".." {
		return domain.HiveAgent{}, domain.ErrNotFound
	}
	body, err := c.get(ctx, agentsPath+url.PathEscape(id), "", agentWhat)
	if err != nil {
		return domain.HiveAgent{}, err
	}
	var a hivev1.AgentRecord
	if err := wire.Unmarshal(body, &a); err != nil {
		return domain.HiveAgent{}, fmt.Errorf("malformed hive agent: %w", err)
	}
	if a.GetId() != id {
		return domain.HiveAgent{}, errors.New("hive returned another agent")
	}
	out := domain.HiveAgent{ID: id, Enabled: true, ProjectID: a.GetProject()}
	// A Hive without the switch can't switch agents off.
	if s := a.GetSwitch(); s != nil {
		out.Enabled = s.GetEnabled()
	}
	// What it was leased for counts, not where it belongs otherwise.
	if p := a.GetCurrentProject(); p != "" {
		out.ProjectID = p
	}
	return out, nil
}
