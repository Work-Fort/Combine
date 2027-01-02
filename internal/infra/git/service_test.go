package git

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestServeGitConfigArgs(t *testing.T) {
	args := ServeGitConfigArgs()
	wantSettings := []string{
		"uploadpack.allowFilter=true",
		"uploadpack.allowAnySHA1InWant=true",
		"receive.advertisePushOptions=true",
		"receive.autogc=false",
		"gc.auto=0",
		"maintenance.auto=false",
		"core.commitGraph=true",
		"fetch.writeCommitGraph=false",
		"core.multiPackIndex=true",
		"pack.useBitmaps=true",
		"pack.useBitmapBoundaryTraversal=true",
		"pack.allowPackReuse=false",
		"core.fsmonitor=false",
	}

	for _, setting := range wantSettings {
		idx := slices.Index(args, setting)
		if idx <= 0 || args[idx-1] != "-c" {
			t.Errorf("missing -c %s in ServeGitConfigArgs: %v", setting, args)
		}
	}
}

func TestServiceErrorIncludesStderr(t *testing.T) {
	// An empty directory is not a repository, so upload-pack fails.
	const want = "does not appear to be a git repository"

	// HTTP passes no stderr writer.
	err := serve(t.Context(), domain.GitUploadPack, t.TempDir(), domain.GitCall{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("without a stderr writer: got error %v, want it to contain %q", err, want)
	}

	// SSH passes one, and the client still gets the output.
	var stderr bytes.Buffer
	err = serve(t.Context(), domain.GitUploadPack, t.TempDir(), domain.GitCall{Stdout: io.Discard, Stderr: &stderr})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("with a stderr writer: got error %v, want it to contain %q", err, want)
	}
	if !strings.Contains(stderr.String(), want) {
		t.Errorf("client stderr: got %q, want it to contain %q", stderr.String(), want)
	}
}

func TestTailBuffer(t *testing.T) {
	var b tailBuffer
	for range 3 {
		b.Write(bytes.Repeat([]byte("x"), maxErrTail-1)) //nolint:errcheck
	}
	b.Write([]byte("end")) //nolint:errcheck
	if got := b.String(); len(got) != maxErrTail || !strings.HasSuffix(got, "xend") {
		t.Errorf("got %d bytes, want the last %d", len(got), maxErrTail)
	}
}
