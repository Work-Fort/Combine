package domain

import (
	"context"
	"errors"
)

// ErrNoPlayer means that a caller is not a signed-in person, or named a player
// without the permission to act for one. It says nothing about any game.
var ErrNoPlayer = errors.New("the caller cannot act as a player")

// Player is a person who plays games, named by their OIDC subject. Get one from
// the check that established who is calling, never from a username.
type Player struct {
	Subject string
}

// GameBuild names one build of a game. The project is a Hive project ID and the
// digest that of the web bundle.
type GameBuild struct {
	ProjectID, GameID, Digest string
}

// GameAccess decides who may open a game. It is all that the save module knows
// about teams and permissions, so that the module can move out of Combine.
type GameAccess interface {
	// MayOpen reports whether player may open build. It is also false if the
	// project is unknown; answer 404 either way. It is false with every error.
	MayOpen(ctx context.Context, player Player, build GameBuild) (bool, error)
}
