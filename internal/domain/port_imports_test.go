package domain_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Nothing goes around the ports. The rule, and how to add a port, is in
// docs/2026-12-27-ports-rule.md. There are no exceptions.

const module = "github.com/Work-Fort/Combine/"

// A layer says what a package may use.
type layer int

const (
	unknownLayer layer = iota
	domainLayer        // types, rules and port interfaces, on the standard library only
	pureLayer          // helpers without I/O that need a library, on top of the domain
	appLayer           // the application, on top of the domain
	drivingLayer       // adapters that call the application: API, SSH, jobs
	drivenLayer        // adapters that implement ports, and the settings file
	commandLayer       // commands other than the server's own package, and the Git hooks
	wiringLayer        // where the server starts and adapters are connected
)

// drivingAdapters call the application. All other adapters are driven by it.
var drivingAdapters = []string{
	"internal/infra/httpapi",
	"internal/infra/jobs",
	"internal/infra/ssh",
	"internal/infra/ssh/cmd",
	"internal/infra/stats",
	appStateAdapters + "/httpapi",
}

// The app state module will move to a service of its own, so it has its ports
// itself, and its adapters in this folder. They may use nothing else of Combine.
const (
	appState         = "internal/app/appstate"
	appStateAdapters = appState + "/adapters"
)

// sharedPackages may be used by every adapter and command: they decide
// nothing and do nothing for Combine. Reasons are in the document.
var sharedPackages = []string{
	"internal/infra/accesslog",
	"internal/infra/certexpiry",
	"internal/infra/clienttls",
	"internal/infra/version",
}

func within(pkg, dir string) bool { return pkg == dir || strings.HasPrefix(pkg, dir+"/") }

func layerOf(pkg string) layer {
	switch {
	case within(pkg, "internal/domain"):
		return domainLayer
	case within(pkg, "internal/pure"):
		return pureLayer
	case slices.Contains(drivingAdapters, pkg):
		return drivingLayer
	case within(pkg, appStateAdapters):
		return drivenLayer
	case within(pkg, "internal/app"):
		return appLayer
	case within(pkg, "internal/infra"), pkg == "internal/config", pkg == "web":
		return drivenLayer
	case pkg == "cmd", pkg == "internal/runtime", pkg == "pkg/embed":
		return wiringLayer
	case within(pkg, "cmd"), pkg == "internal/githook":
		return commandLayer
	}
	return unknownLayer
}

// mayImport says whether a package may use another package of Combine.
func mayImport(from, to string) bool {
	l := layerOf(from)
	if within(from, appStateAdapters) {
		return to == appState
	}
	if from == to || within(to, "internal/domain") {
		return true
	}
	switch l {
	case domainLayer, pureLayer:
		return false
	case appLayer:
		return layerOf(to) == appLayer || layerOf(to) == pureLayer
	case wiringLayer:
		return true
	}
	if slices.Contains(sharedPackages, to) || layerOf(to) == pureLayer {
		return true
	}
	switch l {
	case drivingLayer:
		return layerOf(to) == appLayer ||
			from == "internal/infra/ssh" && to == "internal/infra/ssh/cmd" ||
			from == "internal/infra/httpapi" && to == "web" // the built web UI
	case drivenLayer:
		database := []string{"internal/infra/sqlite", "internal/infra/postgres"}
		// internal/infra is the one place that picks the database adapter for
		// an address. forgecreds has the SQL that both adapters share.
		return from == "internal/infra" && slices.Contains(database, to) ||
			slices.Contains(database, from) && to == "internal/infra/forgecreds"
	case commandLayer:
		// apiclient is how a command calls a Combine that runs elsewhere.
		// runtime reads the policy in force for a command without a server.
		shared := []string{"internal/githook", "internal/infra/apiclient", "internal/runtime"}
		return layerOf(to) == appLayer || within(to, "cmd") || slices.Contains(shared, to)
	}
	return false
}

// names selects names of a package: only the listed ones, or all but those.
type names struct {
	except bool
	list   []string
}

func (n names) has(name string) bool {
	if name == "." { // a dot import brings in every name
		return n.except && len(n.list) == 0
	}
	return slices.Contains(n.list, name) != n.except
}

func only(list string) names   { return names{list: strings.Fields(list)} }
func except(list string) names { return names{except: true, list: strings.Fields(list)} }

var (
	everything = except("")
	nothing    = only("")
)

// Names of packages that only partly do I/O.
var (
	pureFilepath = except("Abs EvalSymlinks Glob Walk WalkDir")
	pureFS       = except("Glob ReadDir ReadFile ReadLink Lstat Stat Sub WalkDir")
	pureNet      = only("AddrError ErrClosed Error IP IPMask IPNet IPv4 IPv6len IPv4len JoinHostPort ParseCIDR ParseError ParseIP SplitHostPort")
	pureSSH      = only("FingerprintSHA256 MarshalAuthorizedKey ParseAuthorizedKey PublicKey")
	pureX509     = except("SystemCertPool")
	pureFmt      = except("Print Printf Println Scan Scanf Scanln")
)

// coreNames says what the application may use of the standard library and of
// other modules. The domain may use only the standard library of it. A package that isn't here is refused: decide
// whether it does I/O before adding it. net/http and os are missing on
// purpose, also for a status constant or an error value.
var coreNames = map[string]names{
	"bufio": everything, "bytes": everything, "cmp": everything, "context": everything,
	"crypto/aes": everything, "crypto/cipher": everything, "crypto/hmac": everything,
	"crypto/rand": everything, "crypto/sha256": everything, "crypto/subtle": everything, "crypto/x509": pureX509,
	"encoding": everything, "encoding/base64": everything, "encoding/hex": everything,
	"encoding/json": everything, "encoding/pem": everything,
	"archive/tar": everything, // reads and writes streams it is given
	"errors":      everything, "fmt": pureFmt, "io": everything, "io/fs": pureFS,
	"iter": everything, "maps": everything, "math": everything, "math/rand/v2": everything,
	"mime": only("ParseMediaType FormatMediaType ErrInvalidMediaParameter"), // the rest reads the system's tables
	"net":  pureNet, "net/netip": everything, "net/url": everything,
	"path": everything, "path/filepath": pureFilepath, "reflect": everything,
	"regexp": everything, "slices": everything, "sort": everything, "strconv": everything,
	"strings": everything, "sync": everything, "sync/atomic": everything, "time": everything,
	"unicode": everything, "unicode/utf8": everything,

	"charm.land/log/v2":                  only("Default Error FromContext Logger"), // logging isn't behind a port
	"github.com/dustin/go-humanize":      everything,
	"github.com/google/uuid":             everything,
	"github.com/hashicorp/golang-lru/v2": everything,
	// Counters in memory; the stats adapter serves them.
	"github.com/prometheus/client_golang/prometheus":          everything,
	"github.com/prometheus/client_golang/prometheus/promauto": everything,
	"github.com/robfig/cron/v3":                               only("ParseStandard Schedule"),
	"golang.org/x/crypto/bcrypt":                              everything,
	"golang.org/x/net/http/httpproxy":                         only("Config"),
	"golang.org/x/text/cases":                                 everything,
	"golang.org/x/text/unicode/norm":                          everything,
	"google.golang.org/protobuf/proto":                        everything,
	"google.golang.org/protobuf/types/known/timestamppb":      everything,
	"github.com/Work-Fort/Proto/wire":                         everything,
	"github.com/Work-Fort/Proto/gen/go/workfort/combine/v1":   everything,
	"github.com/Work-Fort/Proto/gen/go/workfort/common/v1":    everything,
	"github.com/Work-Fort/Proto/gen/go/workfort/policy/v1":    everything,
	"github.com/tailscale/hujson":                             everything, // a parser
}

// pureNames are the libraries that only the helpers in internal/pure may use,
// besides coreNames.
var pureNames = map[string]names{
	"github.com/charmbracelet/x/ansi": only("Strip"),
	"golang.org/x/crypto/ssh":         pureSSH,
}

// inStandardLibrary reports whether a package comes with Go. Any other import
// path starts with a host name, which has a dot.
func inStandardLibrary(pkg string) bool {
	first, _, _ := strings.Cut(pkg, "/")
	return !strings.Contains(first, ".")
}

// adapterNames are the packages with I/O that the API, SSH, jobs and commands
// may use only in part, because the action belongs behind a port. Their own
// transport stays free. An adapter that implements a port isn't checked.
var adapterNames = map[string]names{
	"database/sql":                       nothing,
	"github.com/aymanbagabas/git-module": nothing,
	"github.com/jackc/pgx/v5/stdlib":     nothing,
	"github.com/pressly/goose/v3":        nothing,
	"modernc.org/sqlite":                 nothing,
	"net/smtp":                           nothing,
	"os/exec":                            nothing,
	"plugin":                             nothing,
	"syscall":                            only("SIGHUP SIGINT SIGTERM"),
	"os":                                 only("Args ErrExist ErrNotExist Exit Interrupt IsExist IsNotExist Signal Stderr Stdin Stdout"),
	"path/filepath":                      pureFilepath,
	"net":                                except("DefaultResolver Dial DialIP DialTCP DialTimeout DialUDP DialUnix Dialer Resolver"),
	"net/http":                           except("Client DefaultClient DefaultTransport Get Head NewRequest NewRequestWithContext Post PostForm Transport"),
	"golang.org/x/net/http/httpproxy":    nothing,
}

// commandNames replaces adapterNames for commands: a command also reads the
// files and variables its user names, and calls the API of Combine.
var commandNames = map[string]names{
	"os":            except("StartProcess"),
	"path/filepath": everything,
	"net/http":      everything,
}

// mayUse says whether code of a layer may use a name of a package outside
// Combine.
func mayUse(l layer, pkg, name string) bool {
	switch l {
	case domainLayer:
		n, ok := coreNames[pkg]
		return ok && inStandardLibrary(pkg) && n.has(name)
	case pureLayer:
		if n, ok := pureNames[pkg]; ok {
			return n.has(name)
		}
		fallthrough
	case appLayer:
		n, ok := coreNames[pkg]
		return ok && n.has(name)
	case drivingLayer, commandLayer, wiringLayer:
		if l == wiringLayer && pkg == "syscall" {
			return true // the server's own process, e.g. restarting it
		}
		if n, ok := commandNames[pkg]; ok && l != drivingLayer {
			return n.has(name)
		}
		n, ok := adapterNames[pkg]
		return !ok || n.has(name)
	}
	return true
}

// packageNames has the packages whose name isn't the last part of the path.
var packageNames = map[string]string{
	"github.com/aymanbagabas/git-module":                    "git",
	"github.com/dustin/go-humanize":                         "humanize",
	"github.com/hashicorp/golang-lru/v2":                    "lru",
	"github.com/Work-Fort/Proto/gen/go/workfort/combine/v1": "combinev1",
	"github.com/Work-Fort/Proto/gen/go/workfort/common/v1":  "commonv1",
	"github.com/Work-Fort/Proto/gen/go/workfort/policy/v1":  "policyv1",
}

func packageName(pkg string) string {
	if n, ok := packageNames[pkg]; ok {
		return n
	}
	base := path.Base(pkg)
	if len(base) > 1 && base[0] == 'v' && strings.Trim(base[1:], "0123456789") == "" {
		base = path.Base(path.Dir(pkg))
	}
	return base
}

// A use is one name of a package that a file uses. The name is "import" for
// an import without a name of its own (_), and "." for a dot import.
type use struct{ file, pkg, name string }

func (u use) String() string { return fmt.Sprintf("%s uses %s.%s", u.file, u.pkg, u.name) }

// bypasses counts the uses in a Go file that break the rule.
func bypasses(file string, src []byte) (map[use]int, error) {
	parsed, err := parser.ParseFile(token.NewFileSet(), file, src, 0)
	if err != nil {
		return nil, err
	}
	from := path.Dir(file)
	l := layerOf(from)
	if l == unknownLayer {
		return nil, fmt.Errorf("%s: no layer for the package %s; add it to layerOf", file, from)
	}
	refused := func(pkg, name string) bool {
		if own, ok := strings.CutPrefix(pkg, module); ok {
			return !mayImport(from, own)
		}
		return !mayUse(l, pkg, name)
	}
	found := map[use]int{}
	add := func(pkg, name string) {
		if refused(pkg, name) {
			found[use{file, strings.TrimPrefix(pkg, module), name}]++
		}
	}
	imports := map[string]string{} // name in this file -> path
	seen := map[string]bool{}      // names that are used
	for _, imp := range parsed.Imports {
		pkg, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, err
		}
		name := packageName(pkg)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch name {
		case "_":
			add(pkg, "import")
		case ".":
			add(pkg, ".")
		default:
			imports[name] = pkg
		}
	}
	ast.Inspect(parsed, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		// The parser links local variables to an object, but not imports.
		if x, ok := sel.X.(*ast.Ident); ok && x.Obj == nil {
			if pkg, ok := imports[x.Name]; ok {
				seen[x.Name] = true
				add(pkg, sel.Sel.Name)
			}
		}
		return true
	})
	for name, pkg := range imports {
		// Go refuses unused imports, so the guessed name must be wrong. It
		// doesn't matter where every module may be used.
		if !seen[name] && (l != drivenLayer || strings.HasPrefix(pkg, module)) {
			return nil, fmt.Errorf("%s: %s isn't used under the name %s; add its name to packageNames", file, pkg, name)
		}
	}
	return found, nil
}

// allBypasses reads all code of Combine except tests and their helpers.
func allBypasses(t *testing.T) map[use]int {
	t.Helper()
	const root = "../.."
	found, files := map[use]int{}, 0
	err := filepath.WalkDir(root, func(name string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if e.IsDir() {
			base := e.Name()
			if rel != "." && (strings.HasPrefix(base, ".") || base == "node_modules" || base == "testdata") || rel == "tests" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		uses, err := bypasses(rel, src)
		if err != nil {
			return err
		}
		maps.Copy(found, uses)
		files++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Fatalf("the check looked in the wrong place: %d files", files)
	}
	return found
}

func TestNothingGoesAroundThePorts(t *testing.T) {
	for _, p := range problems(allBypasses(t)) {
		t.Error(p)
	}
}

func problems(found map[use]int) []string {
	var out []string
	for u, n := range found {
		out = append(out, fmt.Sprintf("%s (%d times): use a port of internal/domain, see docs/2026-12-27-ports-rule.md", u, n))
	}
	slices.Sort(out)
	return out
}

// A new use of an adapter or of a process is refused in every kind of package.
func TestNewUseIsRefused(t *testing.T) {
	const src = `package p
import (
	"os/exec"
	"github.com/Work-Fort/Combine/internal/infra/github"
)
var a, b, c = github.New, github.New, exec.Command
`
	for pkg, want := range map[string][]string{
		"internal/domain":        {"internal/infra/github.New (2 times)", "os/exec.Command (1 times)"},
		"internal/pure/sshkey":   {"internal/infra/github.New (2 times)", "os/exec.Command (1 times)"},
		"internal/app/backend":   {"internal/infra/github.New (2 times)", "os/exec.Command (1 times)"},
		"internal/infra/httpapi": {"internal/infra/github.New (2 times)", "os/exec.Command (1 times)"},
		"internal/infra/jobs":    {"internal/infra/github.New (2 times)", "os/exec.Command (1 times)"},
		"internal/infra/ssh":     {"internal/infra/github.New (2 times)", "os/exec.Command (1 times)"},
		"internal/infra/ssh/cmd": {"internal/infra/github.New (2 times)", "os/exec.Command (1 times)"},
		"internal/infra/stats":   {"internal/infra/github.New (2 times)", "os/exec.Command (1 times)"},
		"cmd/combine/admin":      {"internal/infra/github.New (2 times)", "os/exec.Command (1 times)"},
		"cmd/combine/hook":       {"internal/infra/github.New (2 times)", "os/exec.Command (1 times)"},
		"internal/githook":       {"internal/infra/github.New (2 times)", "os/exec.Command (1 times)"},
		// An adapter may run processes.
		"internal/config":     {"internal/infra/github.New (2 times)"},
		"internal/infra/hive": {"internal/infra/github.New (2 times)"},
		"internal/infra/jwk":  {"internal/infra/github.New (2 times)"},
		// The server connects the adapters.
		"cmd":              {"os/exec.Command (1 times)"},
		"internal/runtime": {"os/exec.Command (1 times)"},
		"pkg/embed":        {"os/exec.Command (1 times)"},
	} {
		file := pkg + "/zz_new_use.go"
		found, err := bypasses(file, []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		got := problems(found)
		if len(got) != len(want) {
			t.Errorf("%s: got %q, want %q", pkg, got, want)
			continue
		}
		for i := range got {
			if !strings.HasPrefix(got[i], file+" uses "+want[i]) {
				t.Errorf("%s: got %q, want %q", pkg, got[i], want[i])
			}
		}
	}
}

func TestLayerRules(t *testing.T) {
	const own = module + "internal/"
	for _, tc := range []struct {
		file, pkg, name string
		ok              bool
	}{
		{"internal/domain/x.go", own + "domain/glob", "Match", true},
		{"internal/domain/x.go", own + "app/backend", "New", false},
		{"internal/domain/x.go", own + "config", "Config", false},
		{"internal/domain/x.go", "net/http", "StatusOK", false},
		{"internal/domain/x.go", "path/filepath", "Join", true},
		{"internal/domain/x.go", "path/filepath", "WalkDir", false},
		{"internal/domain/x.go", "example.com/unknown", "Do", false},
		// The domain uses no other module, also not one that the application may.
		{"internal/domain/x.go", "github.com/google/uuid", "UUID", false},
		{"internal/domain/x.go", "github.com/dustin/go-humanize", "ParseBytes", false},
		{"internal/domain/x.go", "github.com/charmbracelet/x/ansi", "Strip", false},
		{"internal/domain/x.go", "golang.org/x/crypto/ssh", "PublicKey", false},
		{"internal/domain/x.go", "golang.org/x/net/http/httpproxy", "Config", false},
		{"internal/domain/x.go", "github.com/Work-Fort/Proto/wire", "Marshal", false},
		{"internal/domain/x.go", "charm.land/log/v2", "Logger", false},
		{"internal/domain/x.go", own + "pure/sshkey", "Parse", false},
		{"internal/domain/glob/x.go", "github.com/google/uuid", "UUID", false},
		{"internal/domain/glob/x.go", "strings", "Cut", true},
		{"internal/pure/sshkey/x.go", own + "domain", "AuthorizedKey", true},
		{"internal/pure/sshkey/x.go", own + "app/backend", "New", false},
		{"internal/pure/sshkey/x.go", own + "infra/accesslog", "Set", false},
		{"internal/pure/sshkey/x.go", "golang.org/x/crypto/ssh", "ParseAuthorizedKey", true},
		{"internal/pure/sshkey/x.go", "golang.org/x/crypto/ssh", "Dial", false},
		{"internal/pure/sshkey/x.go", "os", "ReadFile", false},
		{"internal/app/settings/x.go", own + "pure/sshkey", "Parse", true},
		{"internal/app/settings/x.go", "github.com/google/uuid", "New", true},
		{"internal/app/settings/x.go", "golang.org/x/crypto/ssh", "PublicKey", false},
		{"internal/infra/httpapi/x.go", own + "pure/sshkey", "Parse", true},
		{"internal/infra/git/x.go", own + "pure/sanitize", "Repo", true},
		{"internal/app/appstate/adapters/other/x.go", own + "pure/sanitize", "Repo", false},
		{"internal/app/settings/x.go", own + "app/bundles", "New", true},
		{"internal/app/settings/x.go", own + "infra/accesslog", "Set", false},
		{"internal/app/settings/x.go", "os", "ErrNotExist", false},
		{"internal/app/settings/x.go", "fmt", "Println", false},
		{"internal/app/settings/x.go", "database/sql", "ErrNoRows", false},
		{"internal/app/appstate/x.go", own + "app/appstate/adapters/database", "Open", false},
		{"internal/app/appstate/x.go", "database/sql", "ErrNoRows", false},
		{"internal/app/appstate/x.go", "net/http", "StatusOK", false},
		{"internal/app/appstate/adapters/database/x.go", own + "app/appstate", "Store", true},
		{"internal/app/appstate/adapters/database/x.go", own + "app/appstate/adapters/folder", "New", false},
		{"internal/app/appstate/adapters/database/x.go", own + "app/backend", "New", false},
		{"internal/app/appstate/adapters/database/x.go", own + "domain", "Store", false},
		{"internal/app/appstate/adapters/database/x.go", "database/sql", "Open", true},
		{"internal/app/appstate/adapters/folder/x.go", "os", "Open", true},
		{"internal/app/appstate/adapters/httpapi/x.go", own + "app/appstate", "Module", true},
		{"internal/app/appstate/adapters/httpapi/x.go", own + "app/backend", "New", false},
		{"internal/app/appstate/adapters/httpapi/x.go", "net/http", "StatusOK", true},
		{"internal/app/appstate/adapters/httpapi/x.go", "database/sql", "Open", false},
		{"internal/app/appstate/adapters/other/x.go", "os", "Open", true},
		{"internal/infra/httpapi/x.go", own + "app/appstate/adapters/database", "Open", false},
		{"cmd/x.go", own + "app/appstate/adapters/database", "Open", true},
		{"cmd/cli/x.go", own + "app/appstate/adapters/database", "Open", false},
		{"internal/infra/httpapi/x.go", own + "app/backend", "New", true},
		{"internal/infra/httpapi/x.go", own + "infra/accesslog", "Set", true},
		{"internal/infra/httpapi/x.go", own + "infra/github", "New", false},
		{"internal/infra/httpapi/x.go", "net/http", "StatusOK", true},
		{"internal/infra/httpapi/x.go", "net/http", "DefaultClient", false},
		{"internal/infra/jobs/x.go", "os/exec", "Command", false},
		{"internal/infra/ssh/x.go", "os", "ReadFile", false},
		{"internal/infra/git/x.go", "os/exec", "Command", true},
		{"internal/infra/git/x.go", own + "app/backend", "New", false},
		{"internal/infra/git/x.go", own + "app/policy", "New", false},
		{"internal/infra/x.go", own + "infra/sqlite", "Open", true},
		{"internal/infra/x.go", own + "infra/git", "Open", false},
		{"internal/infra/sqlite/x.go", own + "infra/forgecreds", "New", true},
		{"internal/infra/postgres/x.go", own + "infra/forgecreds", "New", true},
		{"internal/infra/sqlite/x.go", own + "infra/postgres", "Open", false},
		{"internal/infra/httpapi/x.go", own + "infra/forgecreds", "New", false},
		{"cmd/x.go", own + "infra/git", "Open", true},
		{"cmd/x.go", "os/exec", "Command", false},
		{"cmd/cli/x.go", own + "infra/apiclient", "New", true},
		{"cmd/cli/x.go", own + "infra/git", "Open", false},
		{"cmd/cli/x.go", "os", "ReadFile", true},
		{"cmd/combine/hook/x.go", own + "githook", "Run", true},
		{"cmd/policy/x.go", own + "runtime", "LoadPolicyFile", true},
		{"internal/githook/x.go", own + "app/policy", "New", true},
		{"internal/githook/x.go", own + "infra/git", "Open", false},
		{"internal/githook/x.go", own + "runtime", "ResolvePolicy", true},
		{"internal/infra/httpapi/x.go", own + "githook", "Run", false},
		{"internal/infra/httpapi/x.go", own + "runtime", "Start", false},
		{"internal/app/backend/x.go", own + "runtime", "Start", false},
		{"internal/runtime/x.go", own + "infra/git", "Open", true},
		{"internal/runtime/x.go", own + "app/appstate/adapters/database", "Open", true},
		{"internal/runtime/x.go", "os/exec", "Command", false},
		{"pkg/embed/x.go", own + "runtime", "Start", true},
		{"pkg/embed/x.go", own + "githook", "Run", true},
		{"pkg/embed/x.go", "os/exec", "Command", false},
	} {
		src := fmt.Sprintf("package p\nimport p %q\nvar _ = p.%s\n", tc.pkg, tc.name)
		found, err := bypasses(tc.file, []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if ok := len(found) == 0; ok != tc.ok {
			t.Errorf("%s may use %s.%s: %t, want %t", tc.file, tc.pkg, tc.name, ok, tc.ok)
		}
	}

	// Imports without a name of their own count too, and a local variable
	// with the name of an import doesn't.
	for src, want := range map[string]int{
		"import _ \"modernc.org/sqlite\"":                         1,
		"import . \"os\"\nvar _ = Args":                           1,
		"import . \"fmt\"\nvar _ = Errorf":                        1,
		"import \"os\"\nvar _ = os.Args\nfunc f(os T) { os.X() }": 1,
	} {
		found, err := bypasses("internal/app/settings/x.go", []byte("package p\n"+src))
		if err != nil || len(found) != want {
			t.Errorf("%q: %v, %v; want %d", src, found, err, want)
		}
	}
	if _, err := bypasses("internal/app/settings/x.go", []byte("package p\nimport \"example.com/go-odd\"\nvar _ = odd.X")); err == nil {
		t.Error("an import with an unknown package name must be refused")
	}
	if _, err := bypasses("internal/other/x.go", []byte("package p")); err == nil {
		t.Error("a package without a layer must be refused")
	}
}
