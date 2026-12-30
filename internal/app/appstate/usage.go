package appstate

import (
	"context"
	"errors"
	"io/fs"
)

// App is an app of a project.
type App struct{ ProjectID, ID string }

// StoredBytes is what the module stores. Other than Usage, which limits go by, it
// counts each stored file once. Users never share one, also with the same content.
type StoredBytes struct {
	// Users has everyone with a file in a snapshot, by ID.
	Users map[string]UserBytes
	// Pending is the size of the files that wait to be deleted, or nil if it is not
	// known. Files of open writes are neither here nor in Users.
	Pending *int64
	// Problem is StorageProblem. If there is one, the sizes are only those that the
	// files should have.
	Problem string
}

// UserBytes is what the snapshots of one user have, conflicts included.
type UserBytes struct {
	// Apps counts a file for each app that has it, and Total only once.
	Apps  map[App]int64
	Total int64
}

// StoredBytes counts what is stored now. It fails if the database can't be read, or
// while it isn't known which slots were deleted.
func (m *Module) StoredBytes(ctx context.Context) (*StoredBytes, error) {
	if err := m.Prepare(ctx); err != nil {
		return nil, err
	}
	out := &StoredBytes{Users: make(map[string]UserBytes)}
	var unused []string
	var last ObjectUse
	if err := m.store.EachObjectUse(ctx, m.now().UnixMicro(), func(u ObjectUse) error {
		if u.AppID == "" {
			unused = append(unused, ObjectName(u.UserID, u.SHA256))
			return nil
		}
		user, ok := out.Users[u.UserID]
		if !ok {
			user.Apps = make(map[App]int64)
		}
		user.Apps[App{u.ProjectID, u.AppID}] += u.Size
		if u.UserID != last.UserID || u.SHA256 != last.SHA256 {
			user.Total += u.Size
		}
		out.Users[u.UserID], last = user, u
		return nil
	}); err != nil {
		return nil, err
	}

	if out.Problem = m.files.Problem(); out.Problem != "" {
		return out, nil
	}
	// The tables don't have the sizes of these. Some may never have been sent, or
	// are deleted by now.
	var pending int64
	for _, object := range unused {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		size, err := m.files.Size(object)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			m.logger.Warn("can't read the size of unused app state", "err", err)
			return out, nil
		}
		pending += size
	}
	out.Pending = &pending
	return out, nil
}
