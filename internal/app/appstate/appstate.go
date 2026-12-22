// Package appstate keeps what hosted web apps store for a user, in slots that
// belong to one user each. Combine hosts it for now; it will move to a service of
// its own.
//
// So that it can, the module has its own tables, migrations, database
// connections, storage folder and API path, imports no other package of
// Combine, and is imported only by cmd, which connects the two.
// TestModuleIsSeparate checks that.
//
// The messages, path rules and error codes are in workfort/combine/v1.
package appstate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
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

// PathPrefix is where the API is served.
const PathPrefix = "/combine/v1/app-state/"

// Error codes of AppStateError that are not in workfort/combine/v1/app_state.proto.
const (
	codeNotFound           = "not_found"
	codeInvalidRequest     = "invalid_request"
	codeForbidden          = "forbidden"
	codeStorageUnavailable = "storage_unavailable"
	codeInternal           = "internal"
)

const (
	defaultPageSize = 50
	maxPageSize     = 200
	maxLabelLength  = 100 // characters
	maxIDLength     = 200 // bytes
)

// apiError is a refusal that the caller gets to see.
type apiError struct {
	status  int
	code    string
	message string
}

func (e *apiError) Error() string { return e.code + ": " + e.message }

// errNotFound never says whether the thing exists.
var errNotFound = &apiError{http.StatusNotFound, codeNotFound, "not found"}

func invalid(format string, args ...any) error {
	return &apiError{http.StatusBadRequest, codeInvalidRequest, fmt.Sprintf(format, args...)}
}

// Access decides who may use which build.
type Access interface {
	// MayUse reports whether the user may use a build. It is false too if
	// the build does not exist.
	MayUse(ctx context.Context, userID, projectID, appID, bundleDigest string) (bool, error)
}

// Options configures the module.
type Options struct {
	// DSN is a postgres:// URL or an SQLite DSN. The module opens its own
	// connections.
	DSN string
	// Dir is the storage folder. It must exist, because it can be a volume of
	// its own: creating it would hide that the volume is missing.
	Dir string
	// User returns the immutable user ID of the person who signed in, or
	// false if the credentials do not prove that a person is calling.
	User func(*http.Request) (string, bool)
	// Gateway reports whether the app gateway is calling, which may load and
	// write the slot of a user it names. If nil, nobody may.
	Gateway func(*http.Request) bool
	// Access may be nil: then nobody may use any build.
	Access Access
	// Name returns the name of a user to show to other users, or "" if it is not
	// known. It may be nil.
	Name func(ctx context.Context, userID string) (string, error)
	// Limits returns the limits that apply now.
	Limits func(context.Context) (Limits, error)
	// TrustedOrigins are web origins, besides the API's own, whose pages may
	// change app state.
	TrustedOrigins []string
	Logger         *log.Logger
}

// Module is the running module.
type Module struct {
	store   *store
	storage *storage
	access  Access
	user    func(*http.Request) (string, bool)
	gateway func(*http.Request) bool
	name    func(ctx context.Context, userID string) (string, error)
	limits  func(context.Context) (Limits, error)
	csrf    *http.CrossOriginProtection
	logger  *log.Logger
	now     func() time.Time
	stop    func() // ends what Start began

	mu        sync.Mutex
	receiving map[string]chan struct{} // files being received, closed when done

	recordsMu     sync.Mutex
	prepared      atomic.Bool // see prepare
	recordsBehind bool        // the file of deletions lacks some
	folder        *os.File    // the storage folder, locked
}

// Open migrates the module's tables. An unusable storage folder is not an
// error: it is logged, StorageProblem reports it, and new state is refused.
func Open(ctx context.Context, opts Options) (*Module, error) {
	if opts.User == nil || opts.Limits == nil || opts.Logger == nil {
		return nil, errors.New("appstate: User, Limits and Logger are required")
	}
	m := &Module{
		storage: &storage{dir: opts.Dir, recheck: storageRecheck, logger: opts.Logger},
		access:  opts.Access,
		user:    opts.User,
		gateway: opts.Gateway,
		name:    opts.Name,
		limits:  opts.Limits,
		csrf:    http.NewCrossOriginProtection(),
		logger:  opts.Logger,
		now:     time.Now,
		stop:    func() {},

		receiving: make(map[string]chan struct{}),
	}
	for _, origin := range opts.TrustedOrigins {
		if err := m.csrf.AddTrustedOrigin(origin); err != nil {
			opts.Logger.Warn("not trusting a web origin to change app state", "origin", origin, "err", err)
		}
	}
	var err error
	if m.store, err = openStore(ctx, opts.DSN); err != nil {
		return nil, fmt.Errorf("appstate: %w", err)
	}
	m.storage.problem()
	if err := m.prepare(ctx); errors.Is(err, errStorage) {
		opts.Logger.Error("no app state is served until its folder can be read, because it says what was deleted", "err", err)
	} else if err != nil {
		return nil, errors.Join(fmt.Errorf("appstate: %w", err), m.Close())
	}
	return m, nil
}

// Close stops cleaning up and closes the module's database connections.
func (m *Module) Close() error {
	m.stop()
	err := m.store.close()
	m.recordsMu.Lock()
	defer m.recordsMu.Unlock()
	if m.folder != nil {
		err = errors.Join(err, m.folder.Close())
		m.folder = nil
	}
	return err
}

// StorageProblem says in plain words why new state is refused, or returns "". The
// text is safe to show without authentication.
func (m *Module) StorageProblem() string { return m.storage.problem() }

func (m *Module) listSlots(ctx context.Context, userID string, req *combinev1.ListAppStateSlotsRequest) (*combinev1.ListAppStateSlotsResponse, error) {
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
	slots, err := m.store.listSlots(ctx, slotFilter{
		userID:     userID,
		projectID:  req.GetProjectId(),
		appID:      req.GetAppId(),
		digest:     req.GetBundleDigest(),
		labelQuery: strings.ToLower(req.GetLabelQuery()),
		conflicts:  req.GetConflictsOnly(),
		after:      after,
		limit:      size + 1,
	})
	if err != nil {
		return nil, err
	}
	resp := &combinev1.ListAppStateSlotsResponse{}
	if len(slots) > size {
		slots = slots[:size]
		last := slots[size-1]
		resp.NextPageToken = pagePosition{last.updatedAt, last.id}.token()
	}
	for _, s := range slots {
		resp.Slots = append(resp.Slots, s.proto())
	}
	return resp, nil
}

// page checks the paging fields of a request.
func page(pageSize int32, token string) (size int, after *pagePosition, err error) {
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
	if !isSHA256(build.GetBundleDigest()) {
		return invalid("%s.bundle_digest must be 64 lowercase hex characters", field)
	}
	return nil
}

func (m *Module) createSlot(ctx context.Context, userID string, req *combinev1.CreateAppStateSlotRequest) (*combinev1.AppStateSlot, error) {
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
	if m.storage.problem() != "" {
		return nil, errStorage
	}

	now := m.now().UnixMicro()
	s := slot{
		// Only hex digits and hyphens, so an ID also fits in a host name.
		id:        uuid.NewString(),
		userID:    userID,
		projectID: build.GetProjectId(),
		appID:     build.GetAppId(),
		digest:    build.GetBundleDigest(),
		label:     label,
		createdAt: now,
		updatedAt: now,
	}
	if err := m.store.insertSlot(ctx, m.store.db, s); err != nil {
		return nil, err
	}
	return s.proto(), nil
}

func (m *Module) renameSlot(ctx context.Context, userID, slotID, label string) (*combinev1.AppStateSlot, error) {
	label, err := checkLabel(label)
	if err != nil {
		return nil, err
	}
	s, err := m.store.renameSlot(ctx, userID, slotID, label, m.now().UnixMicro())
	if err != nil {
		return nil, err
	}
	return s.proto(), nil
}

func (s slot) proto() *combinev1.AppStateSlot {
	out := &combinev1.AppStateSlot{
		Id:              s.id,
		Build:           &combinev1.AppStateBuild{ProjectId: s.projectID, AppId: s.appID, BundleDigest: s.digest},
		Label:           s.label,
		CreatedAt:       timestamppb.New(time.UnixMicro(s.createdAt)),
		UpdatedAt:       timestamppb.New(time.UnixMicro(s.updatedAt)),
		CurrentRevision: s.revision,
		ConflictCount:   s.conflicts,
	}
	if s.originDigest != "" {
		out.ForkedFrom = &combinev1.AppStateOrigin{
			SlotId: s.originSlotID,
			Build:  &combinev1.AppStateBuild{ProjectId: s.projectID, AppId: s.appID, BundleDigest: s.originDigest},
		}
	}
	if s.sharedByID != "" {
		out.SharedBy = &combinev1.AppStateUser{UserId: s.sharedByID, DisplayName: s.sharedByName}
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

func isSHA256(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}
