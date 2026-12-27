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
internal/infra/hive/bundles.go internal/app/policy Bundles BundlesActive BundlesStale LoadBundles ParseBundles
internal/infra/localseed/import.go internal/app/policy CapActForUser CapAgentKeyManage CapBundleRead CapRepoForgeAdmin IsGlobalCapability KnownCapabilities Parse*3 Policy*2 Rule*4 Save SaveSource SuperAdminGroup*2
`,
}
