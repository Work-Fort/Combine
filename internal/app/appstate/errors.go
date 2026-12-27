package appstate

import (
	"errors"
	"fmt"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
)

// Codes of refusals. Those that are not in workfort/combine/v1/app_state.proto
// come first.
const (
	CodeNotFound           = "not_found"
	CodeInvalidRequest     = "invalid_request"
	CodeForbidden          = "forbidden"
	CodeStorageUnavailable = "storage_unavailable"
	CodeInternal           = "internal"

	CodeStaleRevision    = "stale_revision"
	CodeTooLarge         = "too_large"
	CodeInvalidState     = "invalid_state"
	CodeHashMismatch     = "hash_mismatch"
	CodeMissingFiles     = "missing_files"
	CodeKeyReused        = "key_reused"
	CodeOverQuota        = "over_quota"
	CodeTooManyRequests  = "too_many_requests"
	CodeWrongApp         = "wrong_app"
	CodeInvitationClosed = "invitation_closed"
)

// Error is a refusal that the caller gets to see.
type Error struct {
	Code    string
	Message string
	// Conflict is set for CodeStaleRevision.
	Conflict *combinev1.AppStateConflict
	// RetryAfterSeconds is set for CodeTooManyRequests.
	RetryAfterSeconds int32
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

var (
	// ErrNotFound never says whether the thing exists.
	ErrNotFound = &Error{Code: CodeNotFound, Message: "not found"}
	// ErrInvitationClosed is for an invitation that is not pending any more.
	ErrInvitationClosed = &Error{Code: CodeInvitationClosed, Message: "the invitation was already accepted, declined or withdrawn, or has expired"}
	// ErrInUse means that a server, or another command, uses the storage folder.
	ErrInUse = errors.New("the app state folder is in use by a running server or another command")

	errStorage  = &Error{Code: CodeStorageUnavailable, Message: "app state cannot be stored right now"}
	errWrongApp = &Error{Code: CodeWrongApp, Message: "the destination build is of another project or app"}
)

func refuse(code, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) error {
	return refuse(CodeInvalidRequest, format, args...)
}

func tooLarge(format string, args ...any) error {
	return refuse(CodeTooLarge, format, args...)
}

func invalidState(format string, args ...any) error {
	return refuse(CodeInvalidState, format, args...)
}

func hashMismatch(format string, args ...any) error {
	return refuse(CodeHashMismatch, format, args...)
}
