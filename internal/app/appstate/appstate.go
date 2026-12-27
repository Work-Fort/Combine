// Package appstate keeps what hosted web apps store for a user, in slots that
// belong to one user each. Combine hosts it for now; it will move to a service of
// its own.
//
// So that it can, the module has its own tables, migrations, database
// connections, storage folder and API path, imports no other package of
// Combine, and is imported only by cmd, which connects the two.
// TestModuleIsSeparate checks that.
//
// This package has the rules, and the ports to what does I/O. The folder adapters
// implements them: database has the tables, folder the files, and httpapi serves
// the API.
//
// The messages, path rules and error codes are in workfort/combine/v1.
package appstate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	defaultPageSize = 50
	maxPageSize     = 200
	maxLabelLength  = 100 // characters
	maxIDLength     = 200 // bytes
)

// Access decides who may use which build.
type Access interface {
	// MayUse reports whether the user may use a build. It is false too if
	// the build does not exist.
	MayUse(ctx context.Context, userID, projectID, appID, bundleDigest string) (bool, error)
}

// Options configures the module.
type Options struct {
	// Store has the tables. The module closes it.
	Store Store
	Files Files
	// Access may be nil: then nobody may use any build.
	Access Access
	// Name returns the name of a user to show to other users, or "" if it is not
	// known. It may be nil.
	Name func(ctx context.Context, userID string) (string, error)
	// Limits returns the limits that apply now.
	Limits func(context.Context) (Limits, error)
	Logger *log.Logger
}

// Module is the running module. Its methods for a user take the ID of who signed
// in, and those for the app gateway check the grant each time.
type Module struct {
	store  Store
	files  Files
	access Access
	name   func(ctx context.Context, userID string) (string, error)
	limits func(context.Context) (Limits, error)
	logger *log.Logger
	now    func() time.Time
	stop   func() // ends what Start began

	mu        sync.Mutex
	receiving map[string]chan struct{} // files being received, closed when done

	recordsMu     sync.Mutex
	prepared      atomic.Bool // see Prepare
	recordsBehind bool        // the file of deletions lacks some
	lock          io.Closer   // of the files
}

// Open starts the module, and closes the store if it fails. Unusable files are not
// an error: that is logged, StorageProblem reports it, and new state is refused.
func Open(ctx context.Context, opts Options) (*Module, error) {
	if opts.Store == nil || opts.Files == nil || opts.Limits == nil || opts.Logger == nil {
		err := errors.New("appstate: Store, Files, Limits and Logger are required")
		if opts.Store != nil {
			err = errors.Join(err, opts.Store.Close())
		}
		return nil, err
	}
	m := &Module{
		store:  opts.Store,
		files:  opts.Files,
		access: opts.Access,
		name:   opts.Name,
		limits: opts.Limits,
		logger: opts.Logger,
		now:    time.Now,
		stop:   func() {},

		receiving: make(map[string]chan struct{}),
	}
	m.files.Problem()
	if err := m.Prepare(ctx); errors.Is(err, errStorage) {
		opts.Logger.Error("no app state is served until its folder can be read, because it says what was deleted", "err", err)
	} else if err != nil {
		return nil, errors.Join(fmt.Errorf("appstate: %w", err), m.Close())
	}
	return m, nil
}

// Close stops cleaning up and closes the store.
func (m *Module) Close() error {
	m.stop()
	err := m.store.Close()
	m.recordsMu.Lock()
	defer m.recordsMu.Unlock()
	if m.lock != nil {
		err = errors.Join(err, m.lock.Close())
		m.lock = nil
	}
	return err
}

// StorageProblem says in plain words why new state is refused, or returns "". The
// text is safe to show without authentication.
func (m *Module) StorageProblem() string { return m.files.Problem() }

// ListSlots lists the slots of a user.
func (m *Module) ListSlots(ctx context.Context, userID string, req *combinev1.ListAppStateSlotsRequest) (*combinev1.ListAppStateSlotsResponse, error) {
	if req.GetAppId() != "" && req.GetProjectId() == "" {
		return nil, invalid("app_id needs project_id")
	}
	if req.GetBundleDigest() != "" && req.GetAppId() == "" {
		return nil, invalid("bundle_digest needs project_id and app_id")
	}
	for _, f := range []struct{ name, value string }{
		{"project_id", req.GetProjectId()},
		{"app_id", req.GetAppId()},
		{"bundle_digest", req.GetBundleDigest()},
		{"label_query", req.GetLabelQuery()},
	} {
		if !plainText(f.value) || len(f.value) > maxLabelLength*utf8.UTFMax {
			return nil, invalid("%s is not valid", f.name)
		}
	}
	size, after, err := page(req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}

	// One more than the page tells whether there is another.
	slots, err := m.store.ListSlots(ctx, SlotFilter{
		UserID:     userID,
		ProjectID:  req.GetProjectId(),
		AppID:      req.GetAppId(),
		Digest:     req.GetBundleDigest(),
		LabelQuery: strings.ToLower(req.GetLabelQuery()),
		Conflicts:  req.GetConflictsOnly(),
		After:      after,
		Limit:      size + 1,
	})
	if err != nil {
		return nil, err
	}
	resp := &combinev1.ListAppStateSlotsResponse{}
	if len(slots) > size {
		slots = slots[:size]
		last := slots[size-1]
		resp.NextPageToken = Position{last.UpdatedAt, last.ID}.token()
	}
	for _, s := range slots {
		resp.Slots = append(resp.Slots, s.proto())
	}
	return resp, nil
}

// page checks the paging fields of a request.
func page(pageSize int32, token string) (size int, after *Position, err error) {
	size = int(pageSize)
	switch {
	case size < 0:
		return 0, nil, invalid("page_size must not be negative")
	case size == 0:
		size = defaultPageSize
	case size > maxPageSize:
		size = maxPageSize
	}
	if after, err = parsePageToken(token); err != nil {
		return 0, nil, invalid("page_token is not valid")
	}
	return size, after, nil
}

// checkBuild checks the form of a build in the given field.
func checkBuild(field string, build *combinev1.AppStateBuild) error {
	for _, f := range []struct{ name, value string }{
		{"project_id", build.GetProjectId()},
		{"app_id", build.GetAppId()},
	} {
		if f.value == "" || len(f.value) > maxIDLength || !plainText(f.value) {
			return invalid("%s.%s is missing or not valid", field, f.name)
		}
	}
	if !IsSHA256(build.GetBundleDigest()) {
		return invalid("%s.bundle_digest must be 64 lowercase hex characters", field)
	}
	return nil
}

// CreateSlot creates an empty slot for a build that the user may use.
func (m *Module) CreateSlot(ctx context.Context, userID string, req *combinev1.CreateAppStateSlotRequest) (*combinev1.AppStateSlot, error) {
	build := req.GetBuild()
	if err := checkBuild("build", build); err != nil {
		return nil, err
	}
	label, err := checkLabel(req.GetLabel())
	if err != nil {
		return nil, err
	}
	if err := m.mayUse(ctx, userID, build.GetProjectId(), build.GetAppId(), build.GetBundleDigest()); err != nil {
		return nil, err
	}
	if m.files.Problem() != "" {
		return nil, errStorage
	}

	now := m.now().UnixMicro()
	s := Slot{
		// Only hex digits and hyphens, so an ID also fits in a host name.
		ID:        uuid.NewString(),
		UserID:    userID,
		ProjectID: build.GetProjectId(),
		AppID:     build.GetAppId(),
		Digest:    build.GetBundleDigest(),
		Label:     label,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := m.store.InsertSlot(ctx, s); err != nil {
		return nil, err
	}
	return s.proto(), nil
}

// RenameSlot renames a slot of the user.
func (m *Module) RenameSlot(ctx context.Context, userID, slotID, label string) (*combinev1.AppStateSlot, error) {
	label, err := checkLabel(label)
	if err != nil {
		return nil, err
	}
	s, err := m.store.RenameSlot(ctx, userID, slotID, label, m.now().UnixMicro())
	if err != nil {
		return nil, err
	}
	return s.proto(), nil
}

func (s Slot) proto() *combinev1.AppStateSlot {
	out := &combinev1.AppStateSlot{
		Id:              s.ID,
		Build:           &combinev1.AppStateBuild{ProjectId: s.ProjectID, AppId: s.AppID, BundleDigest: s.Digest},
		Label:           s.Label,
		CreatedAt:       timestamppb.New(time.UnixMicro(s.CreatedAt)),
		UpdatedAt:       timestamppb.New(time.UnixMicro(s.UpdatedAt)),
		CurrentRevision: s.Revision,
		ConflictCount:   s.Conflicts,
	}
	if s.OriginDigest != "" {
		out.ForkedFrom = &combinev1.AppStateOrigin{
			SlotId: s.OriginSlotID,
			Build:  &combinev1.AppStateBuild{ProjectId: s.ProjectID, AppId: s.AppID, BundleDigest: s.OriginDigest},
		}
	}
	if s.SharedByID != "" {
		out.SharedBy = &combinev1.AppStateUser{UserId: s.SharedByID, DisplayName: s.SharedByName}
	}
	return out
}

func checkLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	if label == "" || utf8.RuneCountInString(label) > maxLabelLength || !plainText(label) {
		return "", invalid("label must have 1 to %d characters and no control characters", maxLabelLength)
	}
	return label, nil
}

// plainText reports whether s is valid UTF-8 without control characters.
// PostgreSQL refuses anything else, or a zero byte.
func plainText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// IsSHA256 reports whether s has the form of a SHA-256 in lowercase hex.
func IsSHA256(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}
