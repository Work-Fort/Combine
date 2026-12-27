package domain_test

// portExceptions has every use that went around the ports when the rule came
// in, under the work item that removes it. Each line is a file, the package it
// uses, and the names it uses of it (*2: twice). Only take away from this
// list; a new use needs a port. An entry that isn't needed any more fails the
// test.
var portExceptions = map[string]string{
	// the API, SSH, jobs, commands and other adapters that use an adapter directly
	"wi_efee2aba": `
cmd/combine/admin/admin.go internal/config FromContext
cmd/combine/admin/credentials.go internal/config FromContext
cmd/combine/admin/credentials.go internal/infra/credfile Files*2
cmd/combine/admin/policy.go internal/config FromContext
cmd/combine/admin/token.go internal/infra/auth GenerateAPIKey
cmd/combine/hook/hook.go internal/config Config FromContext
cmd/combine/hook/hook.go internal/infra/hooks PostReceiveHook*2 PostUpdateHook PreReceiveHook*2 UpdateHook
cmd/combine/hook/hook.go os/exec CommandContext
internal/infra/apiclient/client.go internal/infra/auth NewHTTPClient NewMTLSHTTPClient
internal/infra/gitutil/git.go internal/infra/git HEAD Open RefsHeads
internal/infra/gitutil/lfs.go internal/app/policy ActiveFromContext CallerOf
internal/infra/gitutil/lfs.go internal/config Config FromContext*2
internal/infra/gitutil/lfs.go internal/infra/lfs DefaultLocksLimit OperationDownload*2 OperationUpload*4 Pointer*5
internal/infra/gitutil/lfs.go internal/infra/storage NewLocalStorage*2
internal/infra/gitutil/lfs_auth.go internal/config FromContext
internal/infra/gitutil/lfs_auth.go internal/infra/jwk NewPair SigningMethod
internal/infra/gitutil/lfs_auth.go internal/infra/lfs AuthenticateResponse OperationDownload OperationUpload
internal/infra/hive/bundles.go internal/app/policy Bundles BundlesActive BundlesStale LoadBundles ParseBundles
internal/infra/hive/client.go internal/infra/auth NewMTLSHTTPClient
internal/infra/hive/syncer.go internal/infra/health Heartbeat NewHeartbeat
internal/infra/hooks/gen.go internal/config Config
internal/infra/httpapi/access_log.go internal/infra/gitutil ReceivePackService*2 Service*2 UploadArchiveService UploadPackService*2
internal/infra/httpapi/api_admin_keys.go internal/infra/auth GenerateAPIKey
internal/infra/httpapi/api_bundles_visibility.go internal/config FromContext
internal/infra/httpapi/api_pulls.go internal/infra/git ParseClosingKeywords
internal/infra/httpapi/api_tokens.go internal/infra/auth GenerateAPIKey
internal/infra/httpapi/api_webhook_redeliver.go internal/infra/webhook ErrInternalScheme ErrPrivateIP
internal/infra/httpapi/api_webhooks.go internal/infra/webhook ErrInvalidURL
internal/infra/httpapi/auth.go internal/config FromContext KeyPair
internal/infra/httpapi/auth.go internal/infra/auth IsAPIKey*2
internal/infra/httpapi/auth.go internal/infra/gitutil LFSClaims*3
internal/infra/httpapi/context.go internal/config FromContext WithContext
internal/infra/httpapi/context.go internal/infra/health FromContext WithContext
internal/infra/httpapi/git.go internal/config FromContext*4
internal/infra/httpapi/git.go internal/infra/git UpdateServerInfo
internal/infra/httpapi/git.go internal/infra/gitutil EnsureDefaultBranch ReceivePackService*7 Service*5 ServiceCommand*2 UploadArchiveService UploadPackService*5 WritePktline
internal/infra/httpapi/git.go internal/infra/lfs ErrorResponse*5
internal/infra/httpapi/git.go os Stat
internal/infra/httpapi/git_lfs.go internal/config FromContext*4
internal/infra/httpapi/git_lfs.go internal/infra/gitutil LockRefusal*3
internal/infra/httpapi/git_lfs.go internal/infra/lfs ActionDownload ActionUpload ActionVerify BatchRequest BatchResponse DefaultLocksLimit*2 ErrorResponse*60 Link*5 Lock*10 LockCreateRequest LockDeleteRequest LockListResponse*3 LockResponse*3 LockVerifyRequest LockVerifyResponse MediaType*5 ObjectError*4 ObjectResponse*7 OperationDownload*2 OperationUpload*2 Owner*7 Pointer*5 TransferBasic*2
internal/infra/httpapi/git_lfs.go internal/infra/storage NewLocalStorage*4
internal/infra/httpapi/goget.go internal/config Config FromContext
internal/infra/httpapi/health.go internal/infra/health Check FromContext StatusCode
internal/infra/httpapi/http.go internal/config Config FromContext*2
internal/infra/httpapi/http.go internal/infra/auth ExpiringListener RefuseExpiredCert
internal/infra/httpapi/http_auth.go internal/infra/auth ErrUnauthorized*5 ExtractMTLSIdentity HashAPIKey IsAPIKey*2 Validator
internal/infra/httpapi/link_base.go internal/config FromContext
internal/infra/httpapi/server.go internal/config FromContext
internal/infra/jobs/maintenance.go internal/infra/sync NewWorkPool WithWorkPoolLogger
internal/infra/jobs/mirror.go internal/config FromContext
internal/infra/jobs/mirror.go internal/infra/sync NewWorkPool WithWorkPoolLogger
internal/infra/jobs/schedules.go internal/infra/cron Scheduler*2
internal/infra/jobs/upstream_sync.go internal/infra/sync NewWorkPool WithWorkPoolLogger
internal/infra/jwk/jwk.go internal/config Config KeyPair
internal/infra/localseed/import.go internal/app/policy CapActForUser CapAgentKeyManage CapBundleRead CapRepoForgeAdmin IsGlobalCapability KnownCapabilities Parse*3 Policy*2 Rule*4 Save SaveSource SuperAdminGroup*2
internal/infra/localseed/import.go internal/infra/auth APIKeyPrefix HashAPIKey*2
internal/infra/localseed/seed.go internal/infra/auth CheckHTTPURL*2
internal/infra/log/log.go internal/config Config ErrNilConfig IsDebug IsVerbose
internal/infra/ssh/cmd/cmd.go internal/config FromContext
internal/infra/ssh/cmd/git.go internal/config FromContext
internal/infra/ssh/cmd/git.go internal/infra/gitutil EnsureDefaultBranch EnsureWithin ErrInvalidRepo*6 ErrInvalidRequest*2 ErrNotAuthed*6 ErrSystemMalfunction*4 LFSAuthenticateService*2 LFSTransferService*3 ReceivePackService*2 Service*2 ServiceCommand UploadArchiveService*3 UploadPackService*2
internal/infra/ssh/cmd/git.go internal/infra/lfs OperationDownload*3 OperationUpload*3
internal/infra/ssh/cmd/git.go internal/infra/sshutils PublicKeyFromContext*2 SessionFromContext
internal/infra/ssh/middleware.go internal/config Config ContextKey FromContext IsVerbose
internal/infra/ssh/middleware.go internal/infra/sshutils ContextKeySession
internal/infra/ssh/ssh.go internal/config Config FromContext IsDebug
internal/infra/ssh/ssh.go os ReadFile Stat*3
internal/infra/stats/stats.go internal/config Config FromContext
internal/infra/webhook/webhook.go internal/infra/auth ClientTLSConfig
internal/infra/webhook/webhook.go internal/infra/git Open Repository
`,
}
