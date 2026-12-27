package domain_test

// portExceptions has every use that went around the ports when the rule came
// in, under the work item that removes it. Each line is a file, the package it
// uses, and the names it uses of it (*2: twice). Only take away from this
// list; a new use needs a port. An entry that isn't needed any more fails the
// test.
var portExceptions = map[string]string{
	// the API, SSH, jobs, commands and other adapters that use an adapter directly
	"wi_efee2aba": `
cmd/combine/admin/credentials.go internal/config FromContext
cmd/combine/admin/credentials.go internal/infra/credfile Files*2
cmd/combine/admin/policy.go internal/config FromContext
cmd/combine/hook/hook.go internal/config Config FromContext
cmd/combine/hook/hook.go os/exec CommandContext
internal/infra/gitutil/git.go internal/infra/git HEAD Open RefsHeads
internal/infra/gitutil/lfs.go internal/app/policy ActiveFromContext CallerOf
internal/infra/gitutil/lfs.go internal/config Config FromContext*2
internal/infra/gitutil/lfs.go internal/infra/storage NewLocalStorage*2
internal/infra/gitutil/lfs_auth.go internal/config FromContext
internal/infra/gitutil/lfs_auth.go internal/infra/jwk NewPair SigningMethod
internal/infra/hive/bundles.go internal/app/policy Bundles BundlesActive BundlesStale LoadBundles ParseBundles
internal/infra/httpapi/access_log.go internal/infra/gitutil ReceivePackService*2 Service*2 UploadArchiveService UploadPackService*2
internal/infra/httpapi/api_bundles_visibility.go internal/config FromContext
internal/infra/httpapi/auth.go internal/config FromContext KeyPair
internal/infra/httpapi/auth.go internal/infra/gitutil LFSClaims*3
internal/infra/httpapi/context.go internal/config FromContext WithContext
internal/infra/httpapi/git.go internal/config FromContext*4
internal/infra/httpapi/git.go internal/infra/git UpdateServerInfo
internal/infra/httpapi/git.go internal/infra/gitutil EnsureDefaultBranch ReceivePackService*7 Service*5 ServiceCommand*2 UploadArchiveService UploadPackService*5 WritePktline
internal/infra/httpapi/git.go os Stat
internal/infra/httpapi/git_lfs.go internal/config FromContext*4
internal/infra/httpapi/git_lfs.go internal/infra/gitutil LockRefusal*3
internal/infra/httpapi/git_lfs.go internal/infra/storage NewLocalStorage*4
internal/infra/httpapi/goget.go internal/config Config FromContext
internal/infra/httpapi/http.go internal/config Config FromContext*2
internal/infra/httpapi/link_base.go internal/config FromContext
internal/infra/httpapi/server.go internal/config FromContext
internal/infra/jobs/mirror.go internal/config FromContext
internal/infra/jwk/jwk.go internal/config Config KeyPair
internal/infra/localseed/import.go internal/app/policy CapActForUser CapAgentKeyManage CapBundleRead CapRepoForgeAdmin IsGlobalCapability KnownCapabilities Parse*3 Policy*2 Rule*4 Save SaveSource SuperAdminGroup*2
internal/infra/log/log.go internal/config Config ErrNilConfig IsDebug IsVerbose
internal/infra/ssh/cmd/cmd.go internal/config FromContext
internal/infra/ssh/cmd/git.go internal/config FromContext
internal/infra/ssh/cmd/git.go internal/infra/gitutil EnsureDefaultBranch EnsureWithin ErrInvalidRepo*6 ErrInvalidRequest*2 ErrNotAuthed*6 ErrSystemMalfunction*4 LFSAuthenticateService*2 LFSTransferService*3 ReceivePackService*2 Service*2 ServiceCommand UploadArchiveService*3 UploadPackService*2
internal/infra/ssh/cmd/git.go internal/infra/sshutils PublicKeyFromContext*2 SessionFromContext
internal/infra/ssh/middleware.go internal/config Config ContextKey FromContext IsVerbose
internal/infra/ssh/middleware.go internal/infra/sshutils ContextKeySession
internal/infra/ssh/ssh.go internal/config Config FromContext IsDebug
internal/infra/ssh/ssh.go os ReadFile Stat*3
internal/infra/stats/stats.go internal/config Config FromContext
`,
}
