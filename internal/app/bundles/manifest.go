package bundles

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/dustin/go-humanize"
	"golang.org/x/text/unicode/norm"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Limits of one bundle.
const (
	MaxBundleSize = 2 << 30
	MaxFileSize   = 2 << 30
	MaxFiles      = 256
	// MaxCoverSize bounds the cover image, which Scope loads for every game it
	// lists.
	MaxCoverSize = 5 << 20

	maxPathLen = 1024
)

var (
	sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commitPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	// idPattern keeps IDs usable as a folder name and in policy rules.
	idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	// jobPattern is wider: job IDs are only stored.
	jobPattern = regexp.MustCompile(`^[!-~]{1,256}$`)
)

// appNamer is a request that names an app.
type appNamer interface {
	GetProjectId() string
	GetAppId() string
	GetGameId() string
}

// appID returns the app that a request names, in the deprecated game_id if the
// client does not know app_id yet.
func appID(req appNamer) string {
	return cmp.Or(req.GetAppId(), req.GetGameId())
}

// checkApp verifies the project and app that a request names.
func checkApp(req appNamer) error {
	if req.GetGameId() != "" && req.GetGameId() != appID(req) {
		return refuse(CodeInvalidRequest, "app_id and the deprecated game_id differ")
	}
	return checkIDs(req.GetProjectId(), appID(req))
}

func checkIDs(projectID, app string) error {
	switch {
	case !idPattern.MatchString(projectID):
		return refuse(CodeInvalidRequest, "project_id must be 1 to 128 letters, digits, dots, dashes or underscores")
	case !idPattern.MatchString(app):
		return refuse(CodeInvalidRequest, "app_id must be 1 to 128 letters, digits, dots, dashes or underscores")
	}
	return nil
}

// CheckTarget verifies the IDs of a begin request and returns the project and
// app that the caller needs permission for.
func CheckTarget(req *combinev1.BeginWebBundleUploadRequest) (projectID, app string, err error) {
	projectID, app = req.GetProjectId(), appID(req)
	if err := checkApp(req); err != nil {
		return projectID, app, err
	}
	switch {
	case !jobPattern.MatchString(req.GetJobId()):
		err = refuse(CodeInvalidRequest, "job_id must be 1 to 256 printable ASCII characters without spaces")
	case !commitPattern.MatchString(req.GetSourceSha()):
		err = refuse(CodeInvalidRequest, "source_sha must be a full lowercase commit SHA")
	}
	return projectID, app, err
}

// checkManifest verifies m against the rules in web_bundle.proto and returns
// its distinct contents, sorted by SHA-256.
func checkManifest(m *combinev1.WebBundleManifest) ([]domain.WebBundleContent, error) {
	invalid := func(format string, args ...any) ([]domain.WebBundleContent, error) {
		return nil, refuse(CodeInvalidBundle, format, args...)
	}
	if n := len(m.GetFiles()); n > MaxFiles {
		return nil, refuse(CodeTooLarge, "the bundle has %d files; the limit is %d", n, MaxFiles)
	}
	paths := make(map[string]*combinev1.WebBundleFile, len(m.GetFiles()))
	sizes := make(map[string]int64, len(m.GetFiles()))
	var total int64
	for i, f := range m.GetFiles() {
		p := f.GetPath()
		if problem := pathProblem(p); problem != "" {
			return invalid("files[%d]: path %q %s", i, p, problem)
		}
		if paths[p] != nil {
			return invalid("files[%d]: path %q is listed twice", i, p)
		}
		paths[p] = f
		if !sha256Pattern.MatchString(f.GetSha256()) {
			return invalid("files[%d]: sha256 must be 64 lowercase hex characters", i)
		}
		if f.GetSize() < 0 {
			return invalid("files[%d]: size is negative", i)
		}
		if f.GetSize() > MaxFileSize {
			return nil, refuse(CodeTooLarge, "file %q is %s; the limit is %s", p, size(f.GetSize()), size(MaxFileSize))
		}
		if known, ok := sizes[f.GetSha256()]; ok && known != f.GetSize() {
			return invalid("files[%d]: another file has the same sha256 but a different size", i)
		}
		sizes[f.GetSha256()] = f.GetSize()
		if mt := f.GetMediaType(); mt == "" || strings.ContainsFunc(mt, func(r rune) bool { return r < ' ' || r > '~' }) {
			return invalid("files[%d]: media_type must be printable ASCII", i)
		}
		// At most MaxFiles times MaxFileSize, so this cannot overflow.
		total += f.GetSize()
	}
	if total > MaxBundleSize {
		return nil, refuse(CodeTooLarge, "the bundle is %s; the limit is %s", size(total), size(MaxBundleSize))
	}

	launch := m.GetLaunch()
	if paths[launch.GetEntryPoint()] == nil {
		return invalid("launch.entry_point %q is not in the file index", launch.GetEntryPoint())
	}
	if strings.TrimSpace(launch.GetTitle()) == "" {
		return invalid("launch.title is required")
	}
	if c := launch.GetCover(); c != "" {
		f := paths[c]
		if f == nil {
			return invalid("launch.cover %q is not in the file index", c)
		}
		if f.GetSize() > MaxCoverSize {
			return nil, refuse(CodeInvalidCover, "the cover is %s; the limit is %s", size(f.GetSize()), size(MaxCoverSize))
		}
	}

	contents := make([]domain.WebBundleContent, 0, len(sizes))
	for sha, n := range sizes {
		contents = append(contents, domain.WebBundleContent{SHA256: sha, Size: n})
	}
	slices.SortFunc(contents, func(a, b domain.WebBundleContent) int { return strings.Compare(a.SHA256, b.SHA256) })
	return contents, nil
}

func pathProblem(p string) string {
	switch {
	case p == "" || len(p) > maxPathLen:
		return fmt.Sprintf("must be 1 to %d bytes long", maxPathLen)
	case !utf8.ValidString(p) || !norm.NFC.IsNormalString(p):
		return "must be UTF-8 in Unicode NFC"
	case strings.ContainsFunc(p, func(r rune) bool { return r == '\\' || r < 0x20 || r == 0x7f }):
		return "must not contain a backslash or control characters"
	}
	for s := range strings.SplitSeq(p, "/") {
		if s == "" || s == "." || s == ".." {
			return `must be relative, without empty, "." or ".." segments`
		}
	}
	return ""
}

// Digest returns the bundle digest of m, as web_bundle.proto defines it.
func Digest(m *combinev1.WebBundleManifest) string {
	hash := sha256.New()
	field := func(v string) { fmt.Fprintf(hash, "%d:%s\n", len(v), v) }
	launch := m.GetLaunch()
	field("workfort.combine.v1.web-bundle")
	field(launch.GetEntryPoint())
	field(launch.GetTitle())
	field(launch.GetCover())
	field(strconv.Itoa(len(launch.GetControls())))
	for _, c := range launch.GetControls() {
		field(c.GetInput())
		field(c.GetAction())
	}
	files := slices.Clone(m.GetFiles())
	slices.SortFunc(files, func(a, b *combinev1.WebBundleFile) int { return strings.Compare(a.GetPath(), b.GetPath()) })
	field(strconv.Itoa(len(files)))
	for _, f := range files {
		field(f.GetPath())
		field(f.GetSha256())
		field(strconv.FormatInt(f.GetSize(), 10))
		field(f.GetMediaType())
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func size(n int64) string {
	return humanize.IBytes(uint64(min(max(n, 0), math.MaxInt64)))
}
