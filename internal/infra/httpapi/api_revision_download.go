package web

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"charm.land/log/v2"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/revisions"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// downloadStall is how long a client may take for one part of a download. Without it,
	// a client that reads nothing would keep a Git process forever.
	downloadStall = time.Minute
	// sniffBytes is what http.DetectContentType looks at.
	sniffBytes = 512
)

// handleDownloadRevisionFile sends a whole file as bytes. Its refusals are those of the
// other revision reads.
func handleDownloadRevisionFile(w http.ResponseWriter, r *http.Request) {
	started := false
	err := downloadRevisionFile(r, func(f domain.RevisionFile, name string, inline bool) error {
		body := bufio.NewReader(f.Content)
		start, err := body.Peek(sniffBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		h := w.Header()
		h.Set("Cache-Control", "private, no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Length", strconv.FormatInt(f.Size, 10))
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", attachment(name))
		if kind := http.DetectContentType(start); inline && safeImage(kind) {
			h.Set("Content-Type", kind)
			h.Set("Content-Disposition", "inline")
		}
		started = true
		w.WriteHeader(http.StatusOK)
		out := &stallWriter{w: w, control: http.NewResponseController(w)}
		defer out.done()
		_, err = io.CopyN(out, body, f.Size)
		return err
	})
	switch {
	case err == nil:
	case started:
		// The client notices, because it got less than Content-Length.
		log.FromContext(r.Context()).Warn("revision download ended early", "err", err)
	default:
		refuseRevisionRead(w, r, err)
	}
}

func downloadRevisionFile(r *http.Request, send func(f domain.RevisionFile, name string, inline bool) error) error {
	s, q, err := revisionCall(r, []string{"repo_id", "path", "path_bytes", "inline"})
	if err != nil {
		return err
	}
	path, raw, err := revisionPath(q)
	if err != nil {
		return err
	}
	if path == "" {
		path = string(raw)
	}
	inline, err := inlineWanted(q)
	if err != nil {
		return err
	}
	pin := revisions.Pin{Repo: revisionRepo(r), RepoID: q.Get("repo_id"), Commit: mux.Vars(r)["commit_sha"]}
	return s.Download(r.Context(), pin, path, func(f domain.RevisionFile) error {
		return send(f, path[strings.LastIndexByte(path, '/')+1:], inline)
	})
}

func inlineWanted(q url.Values) (bool, error) {
	switch q.Get("inline") {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	}
	return false, domain.ErrRevisionRequest
}

// safeImage reports whether a browser may show a type on this origin. SVG isn't one of
// them, because it can have scripts.
func safeImage(contentType string) bool {
	switch contentType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

// attachment returns a Content-Disposition (RFC 6266) for a file name of any bytes. Names
// that need it also get the exact form, which browsers prefer.
func attachment(name string) string {
	name = strings.Map(func(c rune) rune {
		if !unicode.IsPrint(c) { // also what changes the direction of text
			return '_'
		}
		return c
	}, displayName(name))
	plain := strings.Map(func(c rune) rune {
		if c > unicode.MaxASCII || strings.ContainsRune(`"\%`, c) {
			return '_'
		}
		return c
	}, name)
	out := `attachment; filename="` + plain + `"`
	if plain == name {
		return out
	}
	var exact strings.Builder
	for _, b := range []byte(name) {
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("-._~", b) >= 0 {
			exact.WriteByte(b)
		} else {
			_, _ = fmt.Fprintf(&exact, "%%%02X", b)
		}
	}
	return out + "; filename*=UTF-8''" + exact.String()
}

// stallWriter fails if a write takes longer than downloadStall.
type stallWriter struct {
	w       io.Writer
	control *http.ResponseController
}

func (s *stallWriter) Write(p []byte) (int, error) {
	// Not every ResponseWriter can do it, such as those of tests.
	_ = s.control.SetWriteDeadline(time.Now().Add(downloadStall))
	return s.w.Write(p)
}

// done removes the deadline, which would stay for the next request of the connection.
func (s *stallWriter) done() { _ = s.control.SetWriteDeadline(time.Time{}) }
