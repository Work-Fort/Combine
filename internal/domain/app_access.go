package domain

import (
	"context"
	"errors"
)

// ErrNoUser means that a caller is not a signed-in person, or named a user
// without the permission to act for one. It says nothing about any app.
var ErrNoUser = errors.New("the caller cannot act as a user")

// AppUser is a person who uses apps, named by their OIDC subject. Get one from
// the check that established who is calling, never from a username.
type AppUser struct {
	Subject string
}

// AppBuild names one build of an app. The project is a Hive project ID and the
// digest that of the web bundle.
type AppBuild struct {
	ProjectID, AppID, Digest string
}

// AppAccess decides who may open an app. It is all that the save module knows
// about teams and permissions, so that the module can move out of Combine.
type AppAccess interface {
	// MayOpen reports whether user may open build. It is also false if the
	// project is unknown; answer 404 either way. It is false with every error.
	MayOpen(ctx context.Context, user AppUser, build AppBuild) (bool, error)
}
