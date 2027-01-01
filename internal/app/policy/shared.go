package policy

import (
	"maps"
	"slices"
	"strings"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
)

// This file maps the policy to workfort.policy.v1, the model that every
// WorkFort service shares (docs/policy-v1.md in Proto).

const (
	sharedService = "combine"

	scopeRepo   = "repo"
	scopeBranch = "branch"
	scopeBundle = "bundle"
	scopeTeam   = "team"

	bundleTargetPrefix = "bundle:"
)

// sharedCapability describes one of KnownCapabilities for people.
type sharedCapability struct {
	capability  string
	category    string
	label       string
	description string
	privileged  bool
	// scopeKeys are the keys that narrow the capability in today's checks. Some
	// privileged capabilities have one, because existing rules narrow them.
	scopeKeys []string
}

var (
	byRepo       = []string{scopeRepo}
	byRepoBranch = []string{scopeRepo, scopeBranch}
	byBundle     = []string{scopeBundle}
	byTeam       = []string{scopeTeam}
)

// sharedCapabilities describes every one of KnownCapabilities, in the order that
// the editor shows them.
var sharedCapabilities = []sharedCapability{
	{"repo:read", "Repositories", "Read repositories", "Clone and fetch repositories, browse their files and history, and see their upstream and CI status.", false, byRepo},
	{"repo:write", "Repositories", "Push to repositories", "Push commits, and create, update or delete branches and tags. Also start, re-run and cancel CI. A branch limits all of this to matching branches, without tags, unless it is \"*\".", false, byRepoBranch},
	{"repo:admin", "Repositories", "Administer repositories", "Create, change, rename and delete repositories, and manage how they sync with their upstream.", false, byRepo},
	{CapRepoCreate, "Repositories", "Create repositories for a project", "Create a repository for a Hive project of one's own team. It gives no rights on repositories that exist, and none for the projects of other teams.", false, byRepo},
	{CapRepoForgeAdmin, "Repositories", "Manage forge settings", "Change a repository's settings on its upstream forge (GitHub), and create repositories there.", true, byRepo},
	{CapBuildReceiptVerify, "Repositories", "Verify container builds", "Have Combine check a build of a repository and write a receipt for its container image. It also takes the right to read the repository, and to read the image in Factory.", true, byRepo},

	{CapTransferOffer, "Repositories", "Offer revisions to another Fort", "Offer exact commits of a repository to another Fort, and see and revoke those offers. Only a rule that names this permission gives it; \"*\" and super admin status do not.", true, byRepo},
	{CapTransferFetch, "Repositories", "Fetch offered revisions", "Fetch the commits that were offered to the one who asks. It gives no access to repositories. Only a rule that names this permission gives it; \"*\" and super admin status do not.", true, nil},
	{CapTransferImport, "Repositories", "Import revisions from another Fort", "Import commits that another Fort offered. They stay hidden until somebody promotes them. Only a rule that names this permission gives it; \"*\" and super admin status do not.", true, byRepo},
	{CapTransferPromote, "Repositories", "Promote imported revisions", "Show imported commits on a new branch, never on the default or a protected branch. Only a rule that names this permission gives it; \"*\" and super admin status do not.", true, byRepo},

	{"pr:read", "Pull requests", "Read pull requests", "See pull requests with their changes, comments and reviews.", false, byRepo},
	{"pr:write", "Pull requests", "Write pull requests", "Open, edit and review pull requests. A branch limits only reviewing and closing pull requests on the upstream forge, by their target branch.", false, byRepoBranch},
	{"pr:merge", "Pull requests", "Merge pull requests", "Merge pull requests. A branch limits which target branches they may be merged into.", false, byRepoBranch},

	{"issue:read", "Issues", "Read issues", "See issues and their comments.", false, byRepo},
	{"issue:write", "Issues", "Write issues", "Open, edit, close and comment on issues.", false, byRepo},

	{"webhook:admin", "Webhooks", "Manage webhooks", "See, create, change and delete the webhooks of repositories.", false, byRepo},

	{"key:manage", "Keys", "Manage your own keys", "See, add and delete your own SSH keys and access tokens.", false, nil},
	{CapAgentKeyManage, "Keys", "Manage agents' API keys", "Create, list and revoke the API keys of agents.", true, nil},

	{CapBundleUpload, "Web apps", "Upload web app builds", "Upload builds of web apps and get receipts that vouch for them. For the service that collects builds.", true, byBundle},
	{CapBundleRead, "Web apps", "Read web app builds", "Read the files and manifests of web app builds. For the service that serves the apps.", true, byBundle},
	{CapBundlePromote, "Web apps", "Promote web app builds", "Choose which build of a web app is live, rollbacks included. For the service that approves releases.", true, byBundle},
	{CapActForUser, "Web apps", "Act for a user", "Read web app builds on behalf of a user that the service names. Only a rule that names this permission gives it; \"*\" and super admin status do not.", true, nil},
	{CapBundleUploadForOwner, "Web apps", "Upload builds for an owner", "Upload web app builds for an owner that the service names, who must be allowed to upload them. Only a rule that names this permission gives it; \"*\" and super admin status do not.", true, nil},

	{CapDelegateRepoPreview, "Acting for others", "Preview repositories for a person", "Ask what a new repository would be like for a person that the service names, by that person's own rights. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateRepoCreate, "Acting for others", "Create repositories for a person", "Create a repository on behalf of a person that the service names, who must have the right to create it. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateWebhookCreate, "Acting for others", "Create webhooks for a person", "Add a webhook to a repository on behalf of a person that the service names, who must have the right to do it or have had the repository created in the same setup. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateRepoConditionalDelete, "Acting for others", "Remove unused repositories for a person", "Remove a repository that the service created for the same person, if nobody used or changed it. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateWebhookConditionalDelete, "Acting for others", "Remove unchanged webhooks for a person", "Remove a webhook that the service created for the same person, if nobody changed it. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateImportStart, "Acting for others", "Start imports for a person", "Import a public repository into a new one on behalf of a person that the service names, who must have the right to create it. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateImportStatus, "Acting for others", "Follow imports for a person", "See how an import goes that the service started for the same person. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateImportCancel, "Acting for others", "Cancel imports for a person", "Cancel an import that the service started for the same person. A repository that is there already stays. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateImportResume, "Acting for others", "Resume imports for a person", "Let an import go on that waits because its audience changed, once the person confirmed the new one. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateWorkflowPublish, "Acting for others", "Publish branches for a workflow", "Push one reviewed commit to a branch on a forge for the person or agent that acts in a workflow, with the access that somebody gave for that repository. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateWorkflowOpenPR, "Acting for others", "Open pull requests for a workflow", "Open a pull request on a forge for the person or agent that acts in a workflow, with the text that was approved. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateWorkflowUpdatePR, "Acting for others", "Change pull requests for a workflow", "Change the title and text of a pull request on a forge for the person or agent that acts in a workflow. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateWorkflowMerge, "Acting for others", "Merge for a workflow", "Merge a pull request, here or on a forge, for the person or agent that acts in a workflow. The merge policy of the repository applies to them. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateWorkflowStatus, "Acting for others", "Follow workflow actions", "See how a publication or merge goes that the service started for the same person or agent. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},
	{CapDelegateWorkflowRevoke, "Acting for others", "Stop publishing for a workflow", "Take the right to publish out of the access that a person gave for a repository, once they revoked it. It only takes rights away. Only a grant that names this permission and one team gives it, to a service that the rule names; \"*\" and super admin status do not.", true, byTeam},

	{CapPolicyRead, "Permissions", "Read permissions", "See the permission policy, its earlier revisions and its audit trail.", true, nil},
	{CapPolicyOnboard, "Permissions", "Onboard people and agents", "Change groups and rules that give no privileged permission and apply to no admin. This excludes rules that allow merging, creating or administering repositories, or pushing or managing webhooks without limits. Also see the permission policy.", true, nil},
	{CapPolicyAdmin, "Permissions", "Administer permissions", "Do everything on all repositories and branches, also what later versions add, except what only a rule that names it gives. Also manage server settings, and change the whole permission policy and roll it back, except for who is a super admin.", true, nil},
}

var sharedScopeKeys = []*policyv1.ScopeKey{
	{
		Key: scopeRepo, Label: "Repository", ValueSyntax: "glob",
		Description: "Repository name pattern. \"*\" stands for any text, also with a \"/\". \"self\" stands for the repositories whose Hive project belongs to a team of the person or agent who asks; for a repository named self, write [s]elf. \"self:lead\" stands for the repositories whose Hive project the agent who asks is a Lead of; Hive is asked each time.",
		Examples:    []string{"proto", "flow*", scopeSelf, scopeLead, "*"},
	},
	{
		Key: scopeBranch, Label: "Branch", ValueSyntax: "glob",
		Description: "Branch name pattern. \"*\" stands for any text, also with a \"/\". Tags are not branches: only \"*\" alone includes them. \"" + branchNotDefault + "\" stands for every branch but the default one, and for none while a repository is empty.",
		Examples:    []string{"master", "release/*", branchNotDefault},
	},
	{
		Key: scopeBundle, Label: "Web app", ValueSyntax: "glob",
		Description: "Web app pattern, written <project ID>/<app ID>. \"*\" stands for any text, also with a \"/\".",
		Examples:    []string{"prj_1/app_1", "prj_1/*"},
	},
	{
		Key: scopeTeam, Label: "Team", ValueSyntax: "glob",
		Description: "Hive team ID, written in full. Patterns are refused: permissions to act for others name each team.",
		Examples:    []string{"tm_1"},
	},
}

func sharedCapabilityOf(capability string) sharedCapability {
	i := slices.IndexFunc(sharedCapabilities, func(c sharedCapability) bool { return c.capability == capability })
	if i < 0 {
		return sharedCapability{capability: capability}
	}
	return sharedCapabilities[i]
}

// sharedName returns the canonical shared name of capability.
func sharedName(capability string) string { return sharedService + ":" + capability }

// SharedCapabilities describes every known capability and scope key.
func SharedCapabilities() *policyv1.ListCapabilitiesResponse {
	resp := &policyv1.ListCapabilitiesResponse{Service: sharedService, ScopeKeys: sharedScopeKeys}
	for _, c := range sharedCapabilities {
		resp.Capabilities = append(resp.Capabilities, &policyv1.Capability{
			Name:        sharedName(c.capability),
			Label:       c.label,
			Description: c.description,
			Aliases:     []string{c.capability},
			Privileged:  c.privileged,
			// Only a rule that names it gives it.
			ExplicitOnly: explicitOnly(c.capability),
			ScopeKeys:    c.scopeKeys,
			Category:     c.category,
		})
	}
	return resp
}

// Shared returns the document of p in the shared model: one rule per rule, in
// order, the groups by name, its own bundle assignments, and the tests.
func (p *Policy) Shared() *policyv1.Policy {
	out := &policyv1.Policy{}
	for _, name := range slices.Sorted(maps.Keys(p.Groups)) {
		out.Groups = append(out.Groups, &policyv1.Group{Name: name, Members: p.Groups[name]})
	}
	for i := range p.Combine {
		r := &p.Combine[i]
		out.Rules = append(out.Rules, &policyv1.Rule{Id: r.ID, Description: r.Description, Principals: r.Principals, Grants: r.sharedGrants()})
	}
	for _, a := range p.BundleAssignments {
		out.BundleAssignments = append(out.BundleAssignments, &policyv1.BundleAssignment{
			Id: a.ID, Bundle: a.Bundle, Principals: a.Principals, Scope: a.Scope, Description: a.Description,
		})
	}
	for _, t := range p.Tests {
		out.Tests = append(out.Tests, &policyv1.AssertionTest{
			Name: t.Name, Principal: t.Principal, Resource: t.Resource, Allow: t.Allow, Deny: t.Deny,
		})
	}
	return out
}

// sharedGrants lists what r gives. "*" stays "*" only in a rule for every
// repository and branch. In others it never includes a privileged capability,
// so it becomes the ordinary ones that the rule can give.
func (r *Rule) sharedGrants() []*policyv1.Grant {
	if len(r.Grants) > 0 {
		grants := make([]*policyv1.Grant, 0, len(r.Grants))
		for _, g := range r.Grants {
			grants = append(grants, g.shared())
		}
		return grants
	}
	scoped := r.Repo != "*" || len(r.Branches) > 0
	var caps []string
	add := func(c string) {
		if !slices.Contains(caps, c) {
			caps = append(caps, c)
		}
	}
	for _, name := range r.Capabilities {
		if name != "*" || !scoped {
			add(name)
			continue
		}
		for _, c := range sharedCapabilities {
			// A capability without a repository is never given by a rule for some.
			if !c.privileged && (r.Repo == "*" || slices.Contains(c.scopeKeys, scopeRepo)) {
				add(c.capability)
			}
		}
	}

	var grants []*policyv1.Grant
	for _, name := range caps {
		if name == "*" {
			grants = append(grants, &policyv1.Grant{Permission: "*"})
			continue
		}
		for _, scope := range r.sharedScopes(sharedCapabilityOf(name)) {
			grants = append(grants, &policyv1.Grant{Permission: sharedName(name), Scope: scope})
		}
	}
	return grants
}

// sharedScopes returns the scope of each grant that r makes for c: one per
// branch pattern if branches limit c, else one.
//
// The checks of other capabilities ignore the branches of a rule, so the scope
// leaves them out: showing them would hide access that the rule gives.
func (r *Rule) sharedScopes(c sharedCapability) []map[string]string {
	target := map[string]string{}
	if r.Repo != "*" {
		key, pattern := scopeRepo, r.Repo
		if slices.Contains(c.scopeKeys, scopeBundle) {
			if app, ok := strings.CutPrefix(pattern, bundleTargetPrefix); ok {
				key, pattern = scopeBundle, app
			} else if apps := webAppPattern(pattern); apps != "" {
				// "b*" also matches the target "bundle:prj_1/app_1".
				key, pattern = scopeBundle, apps
			}
			// Any other pattern is for repositories, which these capabilities
			// ignore. It keeps the key "repo" and gives nothing.
		}
		target[key] = pattern
	}
	if len(r.Branches) == 0 || !slices.Contains(c.scopeKeys, scopeBranch) {
		return []map[string]string{target}
	}
	scopes := make([]map[string]string, 0, len(r.Branches))
	for _, branch := range r.Branches {
		scope := maps.Clone(target)
		scope[scopeBranch] = branch
		scopes = append(scopes, scope)
	}
	return scopes
}
