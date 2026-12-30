package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Each Fort gets only its own credential, and the target only the offered bytes.
func TestTransferPull(t *testing.T) {
	const bundle = "the bundle"
	sum := sha256.Sum256([]byte(bundle))
	sent, status, redirect := bundle, "ACTIVE", ""
	var imports int
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer source-token" {
			t.Errorf("the source got %q", got)
		}
		switch {
		case redirect != "":
			http.Redirect(w, r, redirect, http.StatusFound)
		case r.URL.Path == "/api/v1/revision-offers/rof_1":
			fmt.Fprintf(w, `{"offer_id":"rof_1","source_fort_id":"fort_a","head_sha":"%040d","bundle_sha256":"%s","bundle_size_bytes":"%d","status":"REVISION_OFFER_STATUS_%s"}`,
				7, hex.EncodeToString(sum[:]), len(bundle), status)
		case r.URL.Path == "/api/v1/revision-offers/rof_1/bundle":
			_, _ = io.WriteString(w, sent)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":"REVISION_TRANSFER_ERROR_CODE_OFFER_NOT_FOUND","message":"x"}`)
		}
	}))
	defer source.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		imports++
		if got := r.Header.Get("Authorization"); got != "Bearer target-token" {
			t.Errorf("the target got %q", got)
		}
		parts, err := r.MultipartReader()
		if err != nil || r.URL.Path != "/api/v1/repos/team/app/revision-imports" || r.ContentLength <= 0 {
			t.Errorf("%s with %d bytes: %v", r.URL.Path, r.ContentLength, err)
			return
		}
		for _, want := range []struct{ name, kind, text string }{{"request", "application/json", `"approved_base_ref":"refs/heads/main"`}, {"bundle", "application/x-git-bundle", bundle}} {
			part, err := parts.NextRawPart()
			if err != nil {
				t.Error(err)
				return
			}
			body, _ := io.ReadAll(part)
			if part.FormName() != want.name || part.Header.Get("Content-Type") != want.kind || !strings.Contains(strings.ReplaceAll(string(body), " ", ""), strings.ReplaceAll(want.text, " ", "")) {
				t.Errorf("part %v: %s", part.Header, body)
			}
		}
		if _, err := parts.NextRawPart(); err != io.EOF {
			t.Errorf("after the parts: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"import_id":"rim_1","offer_id":"rof_1","commit_shas":["a","b"],"head_sha":"c"}`)
	}))
	defer target.Close()

	tokenFile := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(tokenFile, []byte("source-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"COMBINE_CLIENT_CERT", "COMBINE_CLIENT_KEY", "COMBINE_CA_CERT", "COMBINE_CREDENTIALS_FILE", "COMBINE_TOKEN_FILE"} {
		t.Setenv(name, "")
	}
	t.Setenv("COMBINE_TOKEN", "target-token")
	t.Setenv("COMBINE_SERVER_URL", target.URL)
	pull := func(offer string, more ...string) (string, error) {
		return runCLICmd(t, NewTransferCmd(), "", append([]string{"pull", offer, "--repo", "team/app", "--source-fort", "fort_a", "--source-url", source.URL}, more...)...)
	}
	out, err := pull("rof_1", "--source-token-file", tokenFile)
	if err != nil || !strings.Contains(out, "rim_1") || imports != 1 {
		t.Fatalf("pull: %v: %s", err, out)
	}

	refused := func(name, want string, args ...string) {
		t.Helper()
		if out, err := pull(args[0], args[1:]...); err == nil || !strings.Contains(err.Error(), want) || imports != 1 {
			t.Errorf("%s: %v, %d imports: %s", name, err, imports, out)
		}
	}
	refused("no credential for the source", "source: authentication required", "rof_1")
	refused("unknown offer", "OFFER_NOT_FOUND", "rof_2", "--source-token-file", tokenFile)
	refused("another Fort", "not \"fort_b\"", "rof_1", "--source-token-file", tokenFile, "--source-fort", "fort_b")
	sent = "the bundlf"
	refused("other bytes", "not those of the offer", "rof_1", "--source-token-file", tokenFile)
	sent = bundle + "x"
	refused("more bytes", "not those of the offer", "rof_1", "--source-token-file", tokenFile)
	sent, status = bundle, "REVOKED"
	refused("revoked", "revoked", "rof_1", "--source-token-file", tokenFile)
	redirect = target.URL + "/elsewhere"
	refused("redirect", "API 302", "rof_1", "--source-token-file", tokenFile)
}
