package domain_test

// portExceptions has every use that went around the ports when the rule came
// in, under the work item that removes it. Each line is a file, the package it
// uses, and the names it uses of it (*2: twice). Only take away from this
// list; a new use needs a port. An entry that isn't needed any more fails the
// test.
var portExceptions = map[string]string{
	// Git, LFS and file access in the core
	"wi_fada69e7": `
internal/app/backend/forge.go net/http RoundTripper
internal/app/backend/hooks.go internal/infra/git IsZeroHash*4
internal/app/backend/hooks.go internal/infra/hooks HookArg*4 Hooks
internal/app/backend/hooks.go os Getenv*2
internal/app/backend/lfs.go internal/infra/lfs Client Pointer*3 PointerBlob RecordStoredObject SearchPointerBlobs StoreObject
internal/app/backend/lfs.go internal/infra/storage NewLocalStorage
internal/app/backend/lfs_verify.go internal/infra/lfs HashObject MoveAside Pointer*2
internal/app/backend/lfs_verify.go internal/infra/storage NewLocalStorage Storage
internal/app/backend/mirror.go internal/infra/git Repository
internal/app/backend/mirror.go os Environ
internal/app/backend/mirror.go os/exec CommandContext
internal/app/backend/pr_reconcile.go internal/infra/git ErrRevisionNotExist IsZeroHash*2
internal/app/backend/pull_request.go github.com/aymanbagabas/git-module Commit
internal/app/backend/pull_request.go internal/infra/git ChangedFile Diff MergeResult Repository
internal/app/backend/repo.go internal/infra/git ApplyThroughputConfig InitWithRefFormat MigrateRefs Open*2 Repository SetLocalConfig
internal/app/backend/repo.go internal/infra/hooks GenerateHooksWithPaths
internal/app/backend/repo.go internal/infra/lfs NewClient NewEndpoint Pointer
internal/app/backend/repo.go internal/infra/storage NewLocalStorage
internal/app/backend/repo.go os IsExist MkdirAll*2 ModePerm*3 Open PathSeparator RemoveAll*5 Rename Stat*5 WriteFile*3
internal/app/backend/unpublish.go os Environ
internal/app/backend/unpublish.go os/exec CommandContext
internal/app/backend/upstream.go internal/infra/git ErrReferenceNotExist InitWithRefFormat Repository ZeroOID*4
internal/app/backend/upstream.go internal/infra/hooks GenerateHooksWithPaths
internal/app/backend/upstream.go net DefaultResolver
internal/app/backend/upstream.go os Environ*3 Getenv ReadFile RemoveAll*2 Stat WriteFile
internal/app/backend/upstream.go os/exec CommandContext*5
internal/app/backend/upstream_create.go os Stat
internal/app/backend/upstream_transport.go net Conn*2 Dialer*2
internal/app/backend/upstream_transport.go net/http ProxyURL Request Response Transport*3
internal/app/backend/upstream_transport.go syscall RawConn
internal/app/backend/utils.go internal/infra/git LatestFile Reference*2
internal/app/bundles/backup.go os Link*2 Lstat MkdirAll*2 Open ReadFile Remove*2 Rename*2 SameFile Stat WriteFile
internal/app/bundles/backup.go path/filepath WalkDir
internal/app/bundles/bundles.go os CreateTemp MkdirAll*2 Open*2 ReadDir Remove*4 Rename Stat
internal/app/bundles/read.go os File Open
internal/app/network/network.go os Getenv*2 ReadFile
internal/app/network/snapshot.go os Chtimes CreateTemp Getenv*2 MkdirAll ReadDir*2 ReadFile*3 Remove*2 Rename
internal/app/settings/definitions.go internal/infra/git RefFormatFiles RefFormatReftable*2 ValidateRefFormat
internal/domain/forge_provider.go net/http RoundTripper
internal/domain/upstream_tokens.go os Lstat
internal/domain/upstream_tokens.go path/filepath EvalSymlinks
`,
	// policy, sign-in, webhooks, tasks, health and settings in the core
	"wi_a66d21de": `
internal/app/appaccess/access.go internal/infra/auth Identity*2
internal/app/appaccess/access.go internal/infra/policy CallerOf CapActForUser*2 ProjectOwner Provider*2 Teams*2
internal/app/backend/backend.go internal/infra/task Manager NewManager
internal/app/backend/backend.go internal/infra/webhook EventPayload Redelivery
internal/app/backend/collab.go internal/infra/utils SanitizeRepo*4
internal/app/backend/collab.go internal/infra/webhook CollaboratorEventAdded CollaboratorEventRemoved NewCollaboratorEvent*2 SendEvent*2
internal/app/backend/forge.go internal/infra/utils SanitizeRepo*3
internal/app/backend/hooks.go internal/infra/sshutils ParseAuthorizedKey
internal/app/backend/hooks.go internal/infra/webhook NewBranchTagEvent NewPushEvent SendEvent*2
internal/app/backend/merge_ceiling.go internal/infra/auth IdentityFromContext*2
internal/app/backend/merge_ceiling.go internal/infra/policy ActiveFromContext
internal/app/backend/merge_ceiling.go internal/infra/utils SanitizeRepo
internal/app/backend/pr_reconcile.go internal/config FromContext
internal/app/backend/pr_reconcile.go internal/infra/webhook NewPullRequestMergedEvent SendEvent
internal/app/backend/repo.go internal/infra/task ErrAlreadyStarted
internal/app/backend/repo.go internal/infra/utils Sanitize*2 SanitizeRepo*17 ValidateRepo*4
internal/app/backend/repo.go internal/infra/webhook NewRepositoryEvent*3 RepositoryEventActionDelete RepositoryEventActionRename RepositoryEventActionVisibilityChange SendEvent*3
internal/app/backend/unpublish.go internal/infra/utils SanitizeRepo
internal/app/backend/upstream.go internal/infra/utils SanitizeRepo*4 ValidateRepo
internal/app/backend/upstream.go internal/infra/webhook ValidateIPBeforeDial
internal/app/backend/upstream_create.go internal/infra/utils SanitizeRepo ValidateRepo
internal/app/backend/upstream_poller_health.go internal/infra/health Result*6 SeverityOK*3 SeverityWarning
internal/app/backend/user.go internal/infra/sshutils KeysEqual MarshalAuthorizedKey
internal/app/backend/webhook_redeliver.go internal/infra/webhook Redeliver Redelivery*5
internal/app/backend/webhooks.go internal/infra/webhook ContentType*4 Delivery*6 Event*8 Hook*7 ValidateFormat*2 ValidateWebhookURL*2
internal/app/delegation/audience.go internal/infra/auth Identity
internal/app/delegation/audience.go internal/infra/policy AudienceCount*4 RepoAudience
internal/app/delegation/audience.go internal/infra/principal People
internal/app/delegation/gate.go internal/infra/auth Identity*6
internal/app/delegation/gate.go internal/infra/policy Caller*9 CallerOf*2 CapDelegateRepoCreate CapDelegateRepoPreview Provider ScopeAllows Snapshot*6 Teams*2 WithProviderContext
internal/app/delegation/gate.go internal/infra/principal Preview
internal/app/repoproject/repoproject.go internal/infra/auth Identity*2
internal/app/repoproject/repoproject.go internal/infra/policy CallerOf*2 CapRepoCreate*2 Provider*2
internal/app/repoproject/repoproject.go internal/infra/utils SanitizeRepo*2 ValidateRepo
`,
	// SQL and HTTP in the app state, bundle and network modules
	"wi_d83c22c2": `
internal/app/appstate/appstate.go net/http CrossOriginProtection NewCrossOriginProtection Request*4 StatusBadRequest StatusNotFound
internal/app/appstate/appstate.go os File
internal/app/appstate/deletions.go os File O_APPEND O_CREATE O_WRONLY Open OpenFile ReadFile Stat
internal/app/appstate/deletions.go syscall EWOULDBLOCK Flock LOCK_NB LOCK_SH*2
internal/app/appstate/files.go os CreateTemp Mkdir Open ReadDir Remove*3 Rename Stat
internal/app/appstate/http.go net/http Error Handler HandlerFunc*2 MaxBytesError MaxBytesReader NewServeMux Request*19 ResponseWriter*4 StatusForbidden*2 StatusInternalServerError*2 StatusOK StatusRequestEntityTooLarge StatusUnsupportedMediaType
internal/app/appstate/limits.go net/http StatusConflict StatusInsufficientStorage*2 StatusTooManyRequests
internal/app/appstate/runtime.go net/http StatusConflict*2 StatusRequestEntityTooLarge StatusServiceUnavailable StatusUnprocessableEntity*2
internal/app/appstate/runtime.go os File Open Remove
internal/app/appstate/runtime_http.go net/http HandlerFunc MaxBytesReader Request*9 ResponseWriter*7 ServeMux StatusForbidden*2 StatusRequestEntityTooLarge
internal/app/appstate/runtime_store.go database/sql ErrNoRows*3 NullInt64 NullString Row Rows Tx
internal/app/appstate/share.go net/http StatusConflict*2 StatusUnprocessableEntity
internal/app/appstate/share.go os Open Remove
internal/app/appstate/share_store.go database/sql ErrNoRows*4
internal/app/appstate/storage.go os CreateTemp Mkdir Remove*2 Rename Stat
internal/app/appstate/store.go database/sql DB ErrNoRows Open*2 Result
internal/app/appstate/store.go embed FS
internal/app/appstate/store.go github.com/jackc/pgx/v5/stdlib import
internal/app/appstate/store.go github.com/pressly/goose/v3 DialectPostgres DialectSQLite3 NewProvider Provider WithDisableGlobalRegistry WithTableName
internal/app/appstate/store.go io/fs Sub
internal/app/appstate/store.go modernc.org/sqlite import
internal/app/appstate/transfer.go os Open Remove*3
internal/app/appstate/transfer.go path/filepath WalkDir
internal/app/appstate/transfer.go syscall LOCK_EX
internal/app/bundles/read.go net/http DetectContentType
internal/app/network/network.go golang.org/x/net/http/httpproxy FromEnvironment
internal/app/network/snapshot.go crypto/tls Config*2 VersionTLS12
internal/app/network/snapshot.go crypto/x509 SystemCertPool
internal/app/network/snapshot.go net/http Client*2 DefaultTransport Request Transport
internal/domain/forge_ci.go net/http StatusText
`,
	// the API, SSH, jobs, commands and other adapters that use an adapter directly
	"wi_efee2aba": `
cmd/combine/admin/admin.go internal/config FromContext
cmd/combine/admin/credentials.go internal/config FromContext
cmd/combine/admin/credentials.go internal/infra/credfile Files*2
cmd/combine/admin/lfs.go internal/infra/utils SanitizeRepo
cmd/combine/admin/migrate_refs.go internal/infra/git ApplyThroughputConfig MigrateRefs RefFormatReftable ValidateRefFormat
cmd/combine/admin/migrate_refs.go internal/infra/utils SanitizeRepo
cmd/combine/admin/policy.go internal/config FromContext
cmd/combine/admin/policy.go internal/infra/policy AnySuperAdmin Bootstrap*2 Caller CheckBundles CheckSuperAdmins CheckTeams CheckWildcards LoadFile Parse Policy*3 Resolve Save
cmd/combine/admin/token.go internal/infra/auth GenerateAPIKey
cmd/combine/hook/hook.go internal/config Config FromContext
cmd/combine/hook/hook.go internal/infra/auth Identity NameTrust
cmd/combine/hook/hook.go internal/infra/hooks HookArg*6 PersonEnv PostReceiveHook*2 PostUpdateHook PreReceiveHook*2 UpdateHook
cmd/combine/hook/hook.go internal/infra/policy Bootstrap CallerOf LoadFile Policy*2 Resolve
cmd/combine/hook/hook.go os/exec CommandContext
cmd/policy/policy.go internal/infra/policy LoadFile RunTestsFile
cmd/policy/remote.go internal/infra/policy Parse
internal/config/config.go internal/infra/git RefFormatReftable*3 ValidateRefFormat
internal/config/config.go internal/infra/sshutils MarshalAuthorizedKey ParseAuthorizedKey
internal/infra/apiclient/client.go internal/infra/auth NewHTTPClient NewMTLSHTTPClient
internal/infra/gitutil/git.go internal/infra/git ErrReferenceNotExist*2 HEAD Open RefsHeads
internal/infra/gitutil/lfs.go internal/config Config FromContext*2
internal/infra/gitutil/lfs.go internal/infra/auth IdentityFromContext
internal/infra/gitutil/lfs.go internal/infra/lfs DefaultLocksLimit ErrContentMismatch*2 OperationDownload*2 OperationUpload*4 Pointer*5 RecordStoredObject StoreObject
internal/infra/gitutil/lfs.go internal/infra/policy ActiveFromContext CallerOf
internal/infra/gitutil/lfs.go internal/infra/storage NewLocalStorage*2 Storage
internal/infra/gitutil/lfs_auth.go internal/config FromContext
internal/infra/gitutil/lfs_auth.go internal/infra/auth IdentityFromContext NameVouched
internal/infra/gitutil/lfs_auth.go internal/infra/jwk NewPair SigningMethod
internal/infra/gitutil/lfs_auth.go internal/infra/lfs AuthenticateResponse OperationDownload OperationUpload
internal/infra/hive/bundles.go internal/infra/health Result*6 SeverityOK*2 SeverityWarning*3
internal/infra/hive/bundles.go internal/infra/policy Bundles BundlesActive BundlesStale LoadBundles ParseBundles
internal/infra/hive/client.go internal/infra/auth NewMTLSHTTPClient
internal/infra/hive/syncer.go internal/infra/health Heartbeat NewHeartbeat Result
internal/infra/hooks/gen.go internal/config Config
internal/infra/hooks/gen.go internal/infra/utils SanitizeRepo
internal/infra/httpapi/access_log.go internal/infra/gitutil ReceivePackService*2 Service*2 UploadArchiveService UploadPackService*2
internal/infra/httpapi/api_admin_keys.go internal/infra/auth GenerateAPIKey Identity
internal/infra/httpapi/api_admin_keys.go internal/infra/policy Caller CapAgentKeyManage CapPolicyAdmin*2 IsGlobalCapability KnownCapabilities
internal/infra/httpapi/api_admin_keys.go internal/infra/utils ValidateUsername
internal/infra/httpapi/api_browse.go internal/infra/git BlobLine CommitInfo ErrFileNotFound ErrNotBlob ErrReferenceNotExist ErrRevisionNotExist*3 RefInfo*2 Repository
internal/infra/httpapi/api_bundles.go internal/infra/auth IdentityFromContext*4
internal/infra/httpapi/api_bundles.go internal/infra/policy ActiveFromContext*2 BundleTarget*2 Caller CapBundlePromote*2 CapBundleRead CapBundleUpload*3 CapBundleUploadForOwner Policy
internal/infra/httpapi/api_bundles_builds.go internal/infra/auth IdentityFromContext
internal/infra/httpapi/api_bundles_builds.go internal/infra/policy CapBundlePromote CapBundleRead
internal/infra/httpapi/api_bundles_promoted.go internal/infra/auth IdentityFromContext
internal/infra/httpapi/api_bundles_promoted.go internal/infra/policy CapBundleRead
internal/infra/httpapi/api_bundles_read.go internal/infra/auth IdentityFromContext*2
internal/infra/httpapi/api_bundles_read.go internal/infra/policy CapBundleRead
internal/infra/httpapi/api_bundles_visibility.go internal/config FromContext
internal/infra/httpapi/api_bundles_visibility.go internal/infra/auth IdentityFromContext
internal/infra/httpapi/api_forge.go internal/infra/auth IdentityFromContext*2
internal/infra/httpapi/api_forge.go internal/infra/policy ActiveFromContext*2 CallerOf CapRepoForgeAdmin*3 ScopeAllows
internal/infra/httpapi/api_forge_ci.go internal/infra/auth IdentityFromContext
internal/infra/httpapi/api_forge_pr.go internal/infra/auth IdentityFromContext
internal/infra/httpapi/api_issues.go internal/infra/webhook NewIssueClosedEvent NewIssueCommentEvent NewIssueOpenedEvent NewIssueStatusChangedEvent SendEvent*4
internal/infra/httpapi/api_keys.go internal/infra/auth IdentityFromContext
internal/infra/httpapi/api_keys.go internal/infra/sshutils MarshalAuthorizedKey ParseAuthorizedKey
internal/infra/httpapi/api_policy.go internal/infra/auth Identity*2 IdentityFromContext NameForeign
internal/infra/httpapi/api_policy.go internal/infra/policy AnySuperAdmin CallerOf*3 CanonicalSource CapPolicyAdmin*6 CapPolicyOnboard*2 CapPolicyRead CheckBundles CheckDelegated CheckDelegatedBranches CheckNote CheckSuperAdmins CheckTeams CheckWildcards DiffSuperAdmins ErrInvalidBundles ErrInvalidSuperAdmins ErrInvalidTeams ErrInvalidWildcard ErrProtected ErrSuperAdminRequired Grant*2 KnownCapabilities Parse*4 Policy*16 Provider ProviderFromContext RepoBranches*4 Rule*5 SaveSource Snapshot SourceDatabase TeamState TeamsActive
internal/infra/httpapi/api_policy.go internal/infra/principal ErrNameTaken Preview
internal/infra/httpapi/api_policy_eval.go internal/infra/policy CapPolicyAdmin Evaluator IsScopeKey NewEvaluator Parse SharedPermission SharedPermissionName Snapshot
internal/infra/httpapi/api_policy_eval.go internal/infra/principal People
internal/infra/httpapi/api_policy_shared.go internal/infra/policy CapPolicyAdmin CapPolicyOnboard Parse SharedCapabilities SourceDatabase
internal/infra/httpapi/api_policy_shared_save.go internal/infra/policy CapPolicyAdmin CheckNote*2 Draft*3 ErrInvalidBundles ErrInvalidSuperAdmins ErrInvalidTeams ErrProtected ErrScopedBundle ErrSuperAdminRequired NewDraft*2
internal/infra/httpapi/api_provisioning.go internal/infra/auth IdentityFromContext
internal/infra/httpapi/api_provisioning.go internal/infra/utils SanitizeRepo*2 ValidateRepo
internal/infra/httpapi/api_pulls.go internal/infra/git Commit ErrRefConflict HeadMovedError ParseClosingKeywords
internal/infra/httpapi/api_pulls.go internal/infra/webhook NewIssueClosedEvent NewPullRequestClosedEvent NewPullRequestMergedEvent NewPullRequestOpenedEvent SendEvent*4
internal/infra/httpapi/api_repos.go internal/infra/auth IdentityFromContext
internal/infra/httpapi/api_repos.go internal/infra/git ErrRefConflict ErrReferenceNotExist
internal/infra/httpapi/api_repos.go internal/infra/policy ActiveFromContext CapRepoForgeAdmin ScopeAllows
internal/infra/httpapi/api_reviews.go internal/infra/webhook NewPullRequestReviewEvent SendEvent
internal/infra/httpapi/api_settings.go internal/infra/auth Identity*4 IdentityFromContext
internal/infra/httpapi/api_settings.go internal/infra/policy CapPolicyAdmin*2 ProviderFromContext
internal/infra/httpapi/api_tokens.go internal/infra/auth GenerateAPIKey IdentityFromContext
internal/infra/httpapi/api_tokens.go internal/infra/policy ScopesExceed
internal/infra/httpapi/api_user.go internal/infra/auth IdentityFromContext
internal/infra/httpapi/api_user.go internal/infra/policy CallerOf CapPolicyAdmin ProviderFromContext Snapshot
internal/infra/httpapi/api_webhook_redeliver.go internal/infra/webhook ErrInternalScheme ErrPrivateIP
internal/infra/httpapi/api_webhooks.go internal/infra/webhook ContentType*3 ContentTypeForm*2 ContentTypeJSON ErrInvalidURL Event ParseEvent*2 ValidateFormat*2 ValidateWebhookURL
internal/infra/httpapi/auth.go internal/config FromContext KeyPair
internal/infra/httpapi/auth.go internal/infra/auth Identity*19 IsAPIKey*2 NameVouched
internal/infra/httpapi/auth.go internal/infra/gitutil LFSClaims*3
internal/infra/httpapi/auth.go internal/infra/principal ErrNameTaken*3 Trust
internal/infra/httpapi/context.go internal/config FromContext WithContext
internal/infra/httpapi/context.go internal/infra/health FromContext WithContext
internal/infra/httpapi/context.go internal/infra/policy ProviderFromContext WithProviderContext
internal/infra/httpapi/git.go internal/config FromContext*4
internal/infra/httpapi/git.go internal/infra/auth ContextWithIdentity IdentityFromContext*2
internal/infra/httpapi/git.go internal/infra/git UpdateServerInfo
internal/infra/httpapi/git.go internal/infra/gitutil EnsureDefaultBranch ReceivePackService*7 Service*5 ServiceCommand*2 UploadArchiveService UploadPackService*5 WritePktline
internal/infra/httpapi/git.go internal/infra/hooks PersonEnv
internal/infra/httpapi/git.go internal/infra/lfs ErrorResponse*5
internal/infra/httpapi/git.go internal/infra/policy ActiveFromContext*2
internal/infra/httpapi/git.go internal/infra/principal ErrNameTaken
internal/infra/httpapi/git.go internal/infra/utils SanitizeRepo
internal/infra/httpapi/git.go os Stat
internal/infra/httpapi/git_lfs.go internal/config FromContext*4
internal/infra/httpapi/git_lfs.go internal/infra/gitutil LockRefusal*3
internal/infra/httpapi/git_lfs.go internal/infra/lfs ActionDownload ActionUpload ActionVerify BatchRequest BatchResponse DefaultLocksLimit*2 ErrContentMismatch ErrorResponse*60 HashAlgorithmSHA256 Link*5 Lock*10 LockCreateRequest LockDeleteRequest LockListResponse*3 LockResponse*3 LockVerifyRequest LockVerifyResponse MediaType*5 ObjectError*4 ObjectResponse*7 OperationDownload*2 OperationUpload*2 Owner*7 Pointer*5 RecordStoredObject StoreObject TransferBasic*2
internal/infra/httpapi/git_lfs.go internal/infra/policy ActiveFromContext
internal/infra/httpapi/git_lfs.go internal/infra/storage NewLocalStorage*4
internal/infra/httpapi/goget.go internal/config Config FromContext
internal/infra/httpapi/goget.go internal/infra/utils SanitizeRepo
internal/infra/httpapi/health.go internal/infra/health Check FromContext Result*4 SeverityError*2 SeverityOK StatusCode
internal/infra/httpapi/http.go internal/config Config FromContext*2
internal/infra/httpapi/http.go internal/infra/auth ExpiringListener RefuseExpiredCert
internal/infra/httpapi/http_auth.go internal/infra/auth ContextWithIdentity ErrUnauthorized*5 ExtractMTLSIdentity HashAPIKey Identity*20 IsAPIKey*2 Validator
internal/infra/httpapi/http_auth.go internal/infra/principal Agent ErrNameTaken*2 SignIn Trust
internal/infra/httpapi/link_base.go internal/config FromContext
internal/infra/httpapi/policy_authz.go internal/infra/auth IdentityFromContext
internal/infra/httpapi/policy_authz.go internal/infra/policy ActiveFromContext Caller*3 CallerOf Policy*3 ScopeAllows
internal/infra/httpapi/policy_authz.go internal/infra/utils SanitizeRepo*2
internal/infra/httpapi/server.go internal/config FromContext
internal/infra/jobs/maintenance.go internal/infra/git DisableMultiPackReuse
internal/infra/jobs/maintenance.go internal/infra/sync NewWorkPool WithWorkPoolLogger
internal/infra/jobs/maintenance.go os/exec CommandContext*4
internal/infra/jobs/maintenance.go path/filepath Glob
internal/infra/jobs/mirror.go internal/config FromContext
internal/infra/jobs/mirror.go internal/infra/lfs NewClient NewEndpoint
internal/infra/jobs/mirror.go internal/infra/sync NewWorkPool WithWorkPoolLogger
internal/infra/jobs/schedules.go internal/infra/cron Scheduler*2
internal/infra/jobs/upstream_sync.go internal/infra/sync NewWorkPool WithWorkPoolLogger
internal/infra/jwk/jwk.go internal/config Config KeyPair
internal/infra/lfs/scanner.go internal/infra/git Repository
internal/infra/lfs/store.go internal/infra/storage Storage*4
internal/infra/localseed/import.go internal/infra/auth APIKeyPrefix HashAPIKey*2
internal/infra/localseed/import.go internal/infra/policy CapActForUser CapAgentKeyManage CapBundleRead CapRepoForgeAdmin IsGlobalCapability KnownCapabilities Parse*3 Policy*2 Rule*4 Save SaveSource SuperAdminGroup*2
internal/infra/localseed/seed.go internal/infra/auth CheckHTTPURL*2
internal/infra/localseed/seed.go internal/infra/utils ValidateUsername*4
internal/infra/log/log.go internal/config Config ErrNilConfig IsDebug IsVerbose
internal/infra/policy/own.go internal/infra/git Open
internal/infra/policy/superadmin.go internal/infra/auth Identity NameForeign NameVouched
internal/infra/postgres/identity.go internal/infra/sshutils MarshalAuthorizedKey*2
internal/infra/principal/people.go internal/infra/policy Caller*3 Candidate*3 MayBePerson NamesOne*2 NewPeople People Policy Teams
internal/infra/principal/principal.go internal/infra/auth AuthMethodOIDC Identity*6 NameClaimed*2 NameForeign*3 NameTrust*2 NameVouched*5
internal/infra/principal/principal.go internal/infra/policy ActiveFromContext
internal/infra/sqlite/identity.go internal/infra/sshutils MarshalAuthorizedKey*2
internal/infra/ssh/cmd/cmd.go internal/config FromContext
internal/infra/ssh/cmd/git.go internal/config FromContext
internal/infra/ssh/cmd/git.go internal/infra/auth IdentityFromContext
internal/infra/ssh/cmd/git.go internal/infra/gitutil EnsureDefaultBranch EnsureWithin ErrInvalidRepo*6 ErrInvalidRequest*2 ErrNotAuthed*6 ErrSystemMalfunction*4 LFSAuthenticateService*2 LFSTransferService*3 ReceivePackService*2 Service*2 ServiceCommand UploadArchiveService*3 UploadPackService*2
internal/infra/ssh/cmd/git.go internal/infra/hooks PersonEnv
internal/infra/ssh/cmd/git.go internal/infra/lfs OperationDownload*3 OperationUpload*3
internal/infra/ssh/cmd/git.go internal/infra/policy ActiveFromContext CallerOf*4
internal/infra/ssh/cmd/git.go internal/infra/sshutils MarshalAuthorizedKey PublicKeyFromContext*2 SessionFromContext
internal/infra/ssh/cmd/git.go internal/infra/utils SanitizeRepo*2
internal/infra/ssh/middleware.go internal/config Config ContextKey FromContext IsVerbose
internal/infra/ssh/middleware.go internal/infra/auth Identity IdentityContextKey NameTrust
internal/infra/ssh/middleware.go internal/infra/policy Provider ProviderContextKey
internal/infra/ssh/middleware.go internal/infra/principal Certificate Trust
internal/infra/ssh/middleware.go internal/infra/sshutils ContextKeySession MarshalAuthorizedKey
internal/infra/ssh/ssh.go internal/config Config FromContext IsDebug
internal/infra/ssh/ssh.go internal/infra/policy ProviderFromContext
internal/infra/ssh/ssh.go os ReadFile Stat*3
internal/infra/stats/stats.go internal/config Config FromContext
internal/infra/webhook/branch_tag.go internal/config FromContext
internal/infra/webhook/branch_tag.go internal/infra/git IsZeroHash*4
internal/infra/webhook/issue.go internal/config FromContext
internal/infra/webhook/pull_request.go internal/config FromContext
internal/infra/webhook/push.go internal/config FromContext
internal/infra/webhook/push.go internal/infra/git IsZeroHash
internal/infra/webhook/repository.go internal/config FromContext
internal/infra/webhook/validator.go internal/config FromContext
internal/infra/webhook/webhook.go internal/config FromContext*2
internal/infra/webhook/webhook.go internal/infra/auth ClientTLSConfig
internal/infra/webhook/webhook.go internal/infra/git ErrReferenceNotExist Open Repository
internal/infra/webhook/webhook.go internal/infra/utils SanitizeRepo
`,
}
