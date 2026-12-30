package storageusage

import (
	"context"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
)

// appStateTimeout ends a count of app state that hangs, so that the rest is still
// counted.
const appStateTimeout = 30 * time.Second

// AppState counts what hosted apps store for their users.
type AppState interface {
	// AppStateUsage returns an error if it can't tell who has app state.
	AppStateUsage(ctx context.Context) (*AppStateUsage, error)
}

// AppStateUsage is the app state of everyone.
type AppStateUsage struct {
	// Users has only those with app state, by the subject they sign in with.
	Users map[string]UserAppState
	// Pending is the size of files that nothing uses, or nil if it is unknown.
	Pending *int64
	// Unavailable is set if the files can't be read. Then only who has app state for
	// which app is known, and no size.
	Unavailable bool
}

// UserAppState is the app state of one user.
type UserAppState struct {
	// Apps has the size of the files of each app.
	Apps map[App]int64
	// Size is that of all files, each once.
	Size int64
}

// SetAppState adds app state to the counts. Without it, app state isn't counted or
// mentioned. Set it before the first report.
func (s *Service) SetAppState(a AppState) { s.appState = a }

// appStateCount is the app state in a count.
type appStateCount struct {
	AppStateUsage
	// ownersUnknown is set if it was never known who has app state.
	ownersUnknown bool
}

// countAppState never fails: a problem with app state must not hide the rest.
func (s *Service) countAppState(ctx context.Context, c *count) {
	if s.appState == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, appStateTimeout)
	defer cancel()
	usage, err := s.appState.AppStateUsage(ctx)
	if err == nil {
		c.appState = &appStateCount{AppStateUsage: *usage}
		return
	}
	s.logger.Warn("can't count app state", "err", err)
	c.appState = &appStateCount{AppStateUsage: AppStateUsage{Unavailable: true}, ownersUnknown: true}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Whoever had none is not affected, and must not notice.
	if s.last != nil && s.last.appState != nil {
		c.appState.Users, c.appState.ownersUnknown = s.last.appState.Users, s.last.appState.ownersUnknown
	}
}

// live returns the size of all files. The same content of two users is two files.
func (a *appStateCount) live() (size int64, known bool) {
	if a.Unavailable {
		return 0, false
	}
	for _, u := range a.Users {
		size += u.Size
	}
	return size, true
}

// visible returns the buckets of one user, and the size of what is in them, each file
// once. The size isn't known if one of them may lack it.
func (a *appStateCount) visible(userID string) (buckets []*commonv1.StorageBucket, size int64, known bool) {
	own := a.Users[userID]
	for app, n := range own.Apps {
		// Only its user can delete app state, so there is no cleanup to estimate.
		b := &commonv1.StorageBucket{Kind: KindAppState, Id: app.ProjectID + "/" + app.ID, Name: app.ID}
		if !a.Unavailable {
			b.LiveBytes = &n
		}
		buckets = append(buckets, b)
	}
	if a.Unavailable {
		return buckets, 0, len(buckets) == 0 && !a.ownersUnknown
	}
	return buckets, own.Size, true
}
