// Package provisioning creates and removes repositories and webhooks that a
// service asks for on behalf of a person, by the rules of
// workfort/common/v1/provisioning.proto: a repeated call gives the original result,
// and a cleanup removes only what was never used or changed.
package provisioning

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/log/v2"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	maxKey = 128
	// settleTimeout bounds how long a call whose client may be gone looks for the
	// outcome of its own transaction.
	settleTimeout = 10 * time.Second
	// maxTries bounds how often a call starts again because an equal one that ran
	// at the same time was refused.
	maxTries = 3

	statusOK      = 200
	statusCreated = 201
)

// Config is what a Service works with.
type Config struct {
	Gate  *delegation.Gate
	Store domain.Store
	Files domain.RepoFiles
	Hooks domain.WebhookRules
	// RefFormat returns the ref storage for a new repository.
	RefFormat func(context.Context) (string, error)
	// Forget drops what is cached about the repository with this name.
	Forget func(name string)
	// Imports is for imports in the background. Without it they are refused.
	Imports *Imports
	// Grants is for access to other forges that people gave. Nil refuses it.
	Grants *grants.Service
	// CheckSync checks the branches, tags and mode of an upstream.
	CheckSync func(branches, tags []string, mode string) error
}

// Service makes the changes. A nil *Service refuses all.
type Service struct {
	cfg  Config
	work importWork
}

// New returns a Service.
func New(cfg Config) *Service {
	if cfg.Imports != nil {
		cfg.Imports = cfg.Imports.withDefaults()
	}
	return &Service{cfg: cfg, work: newImportWork()}
}

type contextKey struct{}

// WithContext returns a copy of ctx with s attached.
func WithContext(ctx context.Context, s *Service) context.Context {
	return context.WithValue(ctx, contextKey{}, s)
}

// FromContext returns the Service in ctx, or nil, which refuses everything.
func FromContext(ctx context.Context) *Service {
	s, _ := ctx.Value(contextKey{}).(*Service)
	return s
}

// Refusals.

func refuse(code commonv1.ProvisioningErrorCode, message string) *delegation.Error {
	return &delegation.Error{Code: code, Message: message}
}

func invalid(message string) *delegation.Error {
	return refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT, message)
}

func nameTaken() *delegation.Error {
	return refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_NAME_TAKEN, "The name is taken.")
}

func changed(message string) *delegation.Error {
	return refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_CHANGED, message)
}

func inUse(message string) *delegation.Error {
	return refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_IN_USE, message)
}

func unavailable(message string) *delegation.Error {
	return refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, message)
}

// failed logs err, which the caller doesn't get to see.
func failed(ctx context.Context, what string, err error) *delegation.Error {
	log.FromContext(ctx).Error("provisioning: cannot "+what, "err", err)
	return unavailable("Combine can't do this now. Try again.")
}

// errAgain means that the reserved key is gone, because an equal call that ran at
// the same time was refused.
var errAgain = errors.New("the key was released")

// call is one request with its replay key.
type call struct {
	caller domain.Caller
	claim  delegation.Claim
	key    domain.ProvisioningKey
	hash   string
}

func keyOf(caller domain.Caller, c delegation.Claim, operation delegation.Operation, key string) domain.ProvisioningKey {
	return domain.ProvisioningKey{
		CallerID: caller.Subject, ActorIssuer: c.Issuer, ActorSubject: c.Actor.ID, TeamID: c.TeamID,
		Operation: operation.Permission, Key: key,
	}
}

func checkKey(field, key string) *delegation.Error {
	switch {
	case strings.TrimSpace(key) == "":
		return invalid(field + " is required.")
	case utf8.RuneCountInString(key) > maxKey:
		return invalid(field + " is too long.")
	}
	return nil
}

// newCall derives the replay key and the hash of a normalized request, which has
// no secrets. The key itself is not in the hash.
func newCall(caller domain.Caller, claim delegation.Claim, op delegation.Operation, req proto.Message) (*call, *delegation.Error) {
	m := req.ProtoReflect()
	key := m.Get(m.Descriptor().Fields().ByName("idempotency_key")).String()
	if refused := checkKey("idempotency_key", key); refused != nil {
		return nil, refused
	}
	hash, err := delegation.RequestHash(req, "idempotency_key")
	if err != nil {
		return nil, invalid("The body is not a valid request for this call.")
	}
	return &call{caller: caller, claim: claim, key: keyOf(caller, claim, op, key), hash: hash}, nil
}

// runID identifies the run of a call. Runs of another caller, person or team never
// count as the same one.
func (c *call) runID() string {
	h := sha256.New()
	for _, s := range []string{c.caller.Subject, c.claim.Issuer, c.claim.Actor.ID, c.claim.TeamID, c.claim.RunID} {
		h.Write([]byte(strconv.Itoa(len(s)) + ":" + s))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// same returns the refusal if op belongs to another request.
func (c *call) same(op *domain.ProvisioningOperation) *delegation.Error {
	if op.RequestHash != c.hash {
		return refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT, "This idempotency key was used for another request.")
	}
	return nil
}

// find returns the operation of this call from an earlier try, or nil. Call it
// after the caller and the actor were checked, and before anything else.
func (s *Service) find(ctx context.Context, c *call) (*domain.ProvisioningOperation, *delegation.Error) {
	op, err := s.cfg.Store.LockProvisioning(ctx, c.key)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, failed(ctx, "look up an idempotency key", err)
	}
	return op, c.same(op)
}

func replay(ctx context.Context, op *domain.ProvisioningOperation, into proto.Message) *delegation.Error {
	if err := wire.Unmarshal([]byte(op.Result), into); err != nil {
		return failed(ctx, "read the original result", err)
	}
	return nil
}

func (c *call) operation(resourceID, repo, projectID string) *domain.ProvisioningOperation {
	return &domain.ProvisioningOperation{
		ID: uuid.NewString(), ProvisioningKey: c.key, RequestHash: c.hash,
		ResourceID: resourceID, RepoName: repo, ProjectID: projectID, CreatedAt: time.Now(),
	}
}

// reserve stores op before any effect outside the database. If an equal call was
// faster, it returns the operation of that one.
func (s *Service) reserve(ctx context.Context, c *call, op *domain.ProvisioningOperation) (*domain.ProvisioningOperation, *delegation.Error) {
	for range maxTries {
		created, err := s.cfg.Store.ReserveProvisioning(ctx, op)
		if err != nil {
			return nil, failed(ctx, "reserve an idempotency key", err)
		}
		if created {
			return op, nil
		}
		if other, refused := s.find(ctx, c); refused != nil || other != nil {
			return other, refused
		}
	}
	return nil, unavailable("Combine can't do this now. Try again.")
}

// lock locks the reserved operation op in tx. The operation is Done if an equal
// call finished in the meantime.
func lock(ctx context.Context, tx domain.Store, c *call, op *domain.ProvisioningOperation) (*domain.ProvisioningOperation, error) {
	now, err := tx.LockProvisioning(ctx, c.key)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return nil, errAgain
	case err != nil:
		return nil, err
	}
	if refused := c.same(now); refused != nil {
		return nil, refused
	}
	if !now.Done && now.ID != op.ID {
		return nil, errAgain
	}
	return now, nil
}

// finish stores the result of op in the transaction that has the effects.
func finish(ctx context.Context, tx domain.Store, op *domain.ProvisioningOperation, status int, resourceID string, revision int64, result proto.Message) error {
	raw, err := wire.Marshal(result)
	if err != nil {
		return err
	}
	op.Status, op.ResourceID, op.Revision, op.Result, op.DoneAt = status, resourceID, revision, string(raw), time.Now()
	return tx.FinishProvisioning(ctx, op)
}

// settle finds out what became of op after its transaction reported an error. It
// may have been saved nevertheless: then settle returns true. Otherwise undo runs,
// with the operation locked, and the key is free again.
func (s *Service) settle(ctx context.Context, c *call, op *domain.ProvisioningOperation, undo func(tx domain.Store) error) (saved *domain.ProvisioningOperation, refused *delegation.Error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		now, err := tx.LockProvisioning(ctx, c.key)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return err
		}
		if err != nil || now.ID != op.ID {
			return nil // an equal call undid it already
		}
		if now.Done {
			saved = now
			return nil
		}
		if err := undo(tx); err != nil {
			return err
		}
		return tx.ReleaseProvisioning(ctx, op.ID)
	})
	if err != nil {
		log.FromContext(ctx).Error("provisioning: the outcome is unknown until the call is repeated", "operation", op.ID, "err", err)
		refused = refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OUTCOME_UNKNOWN, "It is not known whether this was done. Repeat the call with the same key.")
		refused.OperationID = op.ID
		return nil, refused
	}
	return saved, nil
}

// clean removes files that nobody can reach. If it fails, Recover does it later.
func (s *Service) clean(ctx context.Context, err error) {
	if err != nil {
		log.FromContext(ctx).Warn("provisioning: cannot remove files that are no longer needed", "err", err)
	}
}

// Recover undoes what calls that were cut off left in the file system. Their keys
// stay reserved, so that repeating them goes on. Run it before the server
// listens.
func (s *Service) Recover(ctx context.Context) error {
	ids, err := s.cfg.Files.Operations()
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		errs = append(errs, s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
			op, err := tx.GetProvisioning(ctx, id)
			if errors.Is(err, domain.ErrNotFound) {
				log.FromContext(ctx).Warn("provisioning: files of an unknown operation were left alone", "operation", id)
				return nil
			}
			if err != nil {
				return err
			}
			// Locked, in case another server runs it now.
			if op, err = tx.LockProvisioning(ctx, op.ProvisioningKey); err != nil || op.ID != id {
				return err
			}
			if op.Operation == delegation.StartImport.Permission {
				return nil // RunImports goes on with it
			}
			if !op.Done {
				if err := s.undo(ctx, tx, op); err != nil {
					return err
				}
			}
			return s.cfg.Files.Clean(id)
		}))
	}
	return errors.Join(errs...)
}

// undo takes back what an operation that isn't done did to the files.
func (s *Service) undo(ctx context.Context, tx domain.Store, op *domain.ProvisioningOperation) error {
	switch op.Operation {
	case delegation.CreateRepo.Permission:
		return s.withdraw(ctx, tx, op)
	case delegation.DeleteRepo.Permission:
		return s.cfg.Files.Restore(op.ID, op.RepoName)
	}
	return nil
}

// withdraw takes the name from a directory that op made without saving it.
func (s *Service) withdraw(ctx context.Context, tx domain.Store, op *domain.ProvisioningOperation) error {
	if _, err := tx.GetRepoByName(ctx, op.RepoName); !errors.Is(err, domain.ErrRepoNotFound) {
		return err // it belongs to that repository now
	}
	maker, _, err := s.cfg.Files.MadeBy(op.RepoName)
	if err != nil || maker != op.ID {
		return err
	}
	return s.cfg.Files.Withdraw(op.ID, op.RepoName)
}

// asRefusal returns the refusal in err, if it is one.
func asRefusal(err error) *delegation.Error {
	var refused *delegation.Error
	if errors.As(err, &refused) {
		return refused
	}
	return nil
}

// supportedAudience refuses a scope that a repository can never have, or that
// says something else than private.
func supportedAudience(scope commonv1.AudienceScope, private bool) *delegation.Error {
	var message string
	wide := []commonv1.AudienceScope{commonv1.AudienceScope_AUDIENCE_SCOPE_FORT, commonv1.AudienceScope_AUDIENCE_SCOPE_PUBLIC}
	switch {
	case scope == commonv1.AudienceScope_AUDIENCE_SCOPE_MEMBERS:
		message = "A repository can't be limited to named members. Choose the team."
	case scope == commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM && !private:
		message = "A repository for the team must be private."
	case slices.Contains(wide, scope) && private:
		message = "A private repository can't be for more than the team."
	case scope != commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM && !slices.Contains(wide, scope):
		message = "Choose who may see the repository."
	default:
		return nil
	}
	return refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_AUDIENCE_UNSUPPORTED, message)
}
