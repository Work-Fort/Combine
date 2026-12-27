package domain

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ForgeProviderGitHub is the provider of repositories on github.com.
const ForgeProviderGitHub = "github"

// ForgeHostGitHub is the web host of GitHub.
const ForgeHostGitHub = "github.com"

// forgeProviders maps the web hosts of known forges to their provider.
var forgeProviders = map[string]string{ForgeHostGitHub: ForgeProviderGitHub}

var forgeNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// Provider names the forge that hosts the repository, or is empty if its host
// is not a known forge.
func (r ForgeRepoRef) Provider() string { return forgeProviders[strings.ToLower(r.Host)] }

// ForgeRepoFromURL returns the forge repository that an https or SSH upstream
// URL names. It is false for hosts that are not a known forge.
func ForgeRepoFromURL(rawURL string) (ForgeRepoRef, bool) {
	rawURL = strings.TrimSpace(rawURL)
	var host, path string
	if !strings.Contains(rawURL, "://") {
		userHost, p, found := strings.Cut(rawURL, ":")
		if !found {
			return ForgeRepoRef{}, false
		}
		host, path = userHost[strings.LastIndex(userHost, "@")+1:], p
	} else {
		u, err := url.Parse(rawURL)
		if err != nil || u.Scheme == "https" && u.Port() != "" && u.Port() != "443" {
			return ForgeRepoRef{}, false
		}
		host, path = u.Hostname(), u.Path
	}
	ref := ForgeRepoRef{Host: strings.ToLower(host)}
	if ref.Provider() == "" {
		return ForgeRepoRef{}, false
	}
	var found bool
	ref.Owner, ref.Name, found = strings.Cut(strings.Trim(path, "/"), "/")
	ref.Name = strings.TrimSuffix(ref.Name, ".git")
	for _, s := range []string{ref.Owner, ref.Name} {
		if !forgeNameRe.MatchString(s) || s == "." || s == ".." {
			return ForgeRepoRef{}, false
		}
	}
	return ref, found
}

// ForgeAdapter creates the ports to one provider's forge. The adapters are
// chosen where the server is put together, by provider.
type ForgeAdapter interface {
	NewForge(env ForgeEnv) (Forge, error)
	NewEvents(env ForgeEnv) (ForgeEvents, error)
}

// ForgeEnv is what Combine gives an adapter to reach its forge.
type ForgeEnv struct {
	// Network returns the network settings for a request. Take them anew for
	// each one, since they can change at any time.
	Network func(ctx context.Context) (UpstreamNetwork, error)
	// AllowPrivate allows connections to private addresses. Without it the
	// adapter must refuse them when it connects, not only before.
	AllowPrivate bool
	// CheckAPI refuses an API that tokens must not be sent to.
	CheckAPI func(api ForgeAPI) error
	// Token returns the token for a repository's owner, which is empty for
	// anonymous requests to the API at apiURL.
	Token func(ctx context.Context, repo ForgeRepoRef, apiURL string) (string, error)
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// ForgeAPI is the API an adapter wants to use.
type ForgeAPI struct {
	// Forge is the forge's display name, e.g. "GitHub".
	Forge string
	URL   string
	// Host is the forge's own API host. Allowing WebHost allows it too; any
	// other host must be allowed itself.
	Host    string
	WebHost string
}
