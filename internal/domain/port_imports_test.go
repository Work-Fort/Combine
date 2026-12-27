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
// docs/2026-12-27-ports-rule.md. The cases that existed when the rule came in
// are in port_exceptions_test.go; that list may only get shorter.

const module = "github.com/Work-Fort/Combine/"

// A layer says what a package may use.
type layer int

const (
	unknownLayer layer = iota
	domainLayer        // types, rules and port interfaces
	appLayer           // the application, on top of the domain
	drivingLayer       // adapters that call the application: API, SSH, jobs
	drivenLayer        // adapters that implement ports, and the settings file
	commandLayer       // commands other than the server's own package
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
	case slices.Contains(drivingAdapters, pkg):
		return drivingLayer
	case within(pkg, appStateAdapters):
		return drivenLayer
	case within(pkg, "internal/app"):
		return appLayer
	case within(pkg, "internal/infra"), pkg == "internal/config", pkg == "web":
		return drivenLayer
	case pkg == "cmd":
		return wiringLayer
	case within(pkg, "cmd"):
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
	case domainLayer:
		return false
	case appLayer:
		return layerOf(to) == appLayer
	case wiringLayer:
		return true
	}
	if slices.Contains(sharedPackages, to) {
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
		return layerOf(to) == appLayer || within(to, "cmd") || to == "internal/infra/apiclient"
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
	pureSSH      = only("FingerprintLegacyMD5 FingerprintSHA256 MarshalAuthorizedKey ParseAuthorizedKey ParsePublicKey PublicKey")
	pureX509     = except("SystemCertPool")
	pureFmt      = except("Print Printf Println Scan Scanf Scanln")
)

// coreNames says what the domain and the application may use of the standard
// library and of other modules. A package that isn't here is refused: decide
// whether it does I/O before adding it. net/http and os are missing on
// purpose, also for a status constant or an error value.
var coreNames = map[string]names{
	"bufio": everything, "bytes": everything, "cmp": everything, "context": everything,
	"crypto/aes": everything, "crypto/cipher": everything,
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
	"github.com/charmbracelet/x/ansi":    only("Strip"),
	"github.com/dustin/go-humanize":      everything,
	"github.com/google/uuid":             everything,
	"github.com/hashicorp/golang-lru/v2": everything,
	// Counters in memory; the stats adapter serves them.
	"github.com/prometheus/client_golang/prometheus":          everything,
	"github.com/prometheus/client_golang/prometheus/promauto": everything,
	"github.com/robfig/cron/v3":                               only("ParseStandard Schedule"),
	"golang.org/x/crypto/bcrypt":                              everything,
	"golang.org/x/crypto/ssh":                                 pureSSH,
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
	case domainLayer, appLayer:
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

// readExceptions reads lines of "file package name name*count ...".
func readExceptions(lists map[string]string) (map[use]int, map[use]string, error) {
	counts, items := map[use]int{}, map[use]string{}
	for item, list := range lists {
		for line := range strings.Lines(list) {
			f := strings.Fields(line)
			if len(f) == 0 {
				continue
			}
			if len(f) < 3 {
				return nil, nil, fmt.Errorf("%s: no names in %q", item, line)
			}
			for _, word := range f[2:] {
				name, times, many := strings.Cut(word, "*")
				n := 1
				if many {
					var err error
					if n, err = strconv.Atoi(times); err != nil || n < 2 {
						return nil, nil, fmt.Errorf("%s: bad count in %q", item, word)
					}
				}
				u := use{f[0], f[1], name}
				if counts[u] != 0 {
					return nil, nil, fmt.Errorf("%s is listed twice", u)
				}
				counts[u], items[u] = n, item
			}
		}
	}
	return counts, items, nil
}

// compare lists the uses that aren't on the list, and the entries that aren't
// needed any more.
func compare(found, listed map[use]int, items map[use]string) []string {
	var problems []string
	for u, n := range found {
		if have := listed[u]; n > have {
			problems = append(problems, fmt.Sprintf("%s (%d times, %d on the list): use a port of internal/domain, see docs/2026-12-27-ports-rule.md", u, n, have))
		}
	}
	for u, n := range listed {
		if have := found[u]; have < n {
			problems = append(problems, fmt.Sprintf("%s only %d times now, not %d: shorten the list of %s", u, have, n, items[u]))
		}
	}
	slices.Sort(problems)
	return problems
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
	listed, items, err := readExceptions(portExceptions)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range compare(allBypasses(t), listed, items) {
		t.Error(p)
	}
}

// A new use is refused, also in a package or file that is on the list and
// also of something that the package already uses.
func TestNewUseIsRefused(t *testing.T) {
	const file = "internal/app/backend/listed.go"
	listed, items, err := readExceptions(map[string]string{"wi_test": `
		internal/app/backend/listed.go internal/infra/git Open*2
		internal/app/backend/listed.go os/exec Command
	`})
	if err != nil {
		t.Fatal(err)
	}
	const imports = `package backend
import (
	"os/exec"
	"github.com/Work-Fort/Combine/internal/infra/git"
)
`
	const known = imports + `
var a, b, c = git.Open, git.Open, exec.Command
`
	for _, tc := range []struct {
		name, file, src string
		want            []string // parts of the problems, in order
	}{
		{"as listed", file, known, nil},
		{"another name", file, known + "var d = git.InitWithRefFormat", []string{"git.InitWithRefFormat (1 times, 0 on the list)"}},
		{"the same name once more", file, known + "func d() { git.Open() }", []string{"git.Open (3 times, 2 on the list)"}},
		{"one use less", file, imports + "var a, c = git.Open, exec.Command", []string{"git.Open only 1 times now, not 2: shorten the list of wi_test"}},
		{"another file of the package", "internal/app/backend/new.go", known, []string{
			"listed.go uses internal/infra/git.Open only 0", "listed.go uses os/exec.Command only 0",
			"new.go uses internal/infra/git.Open (2 times, 0", "new.go uses os/exec.Command (1 times, 0",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found, err := bypasses(tc.file, []byte(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			got := compare(found, listed, items)
			if len(got) != len(tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			for i := range got {
				if !strings.Contains(got[i], tc.want[i]) {
					t.Errorf("got %q, want %q", got[i], tc.want[i])
				}
			}
		})
	}
}

// The real list excuses nothing new in any package that is on it.
func TestListedPackagesRefuseNewUse(t *testing.T) {
	listed, items, err := readExceptions(portExceptions)
	if err != nil {
		t.Fatal(err)
	}
	found := allBypasses(t)
	packages := map[string]bool{}
	for u := range listed {
		packages[path.Dir(u.file)] = true
	}
	for pkg := range packages {
		if pkg == "cmd" {
			continue // may use every adapter
		}
		file := pkg + "/zz_new_use.go"
		added, err := bypasses(file, []byte(`package p
import "github.com/Work-Fort/Combine/internal/infra/github"
var _ = github.New
`))
		if err != nil {
			t.Fatal(err)
		}
		maps.Copy(added, found)
		if got := compare(added, listed, items); len(got) != 1 || !strings.HasPrefix(got[0], file+" uses internal/infra/github.New ") {
			t.Errorf("a new use in %s gives %q", pkg, got)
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
		{"internal/infra/git/x.go", own + "infra/policy", "New", false},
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
