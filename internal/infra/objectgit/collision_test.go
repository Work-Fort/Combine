package objectgit

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/pjbgf/sha1cd"

	"github.com/Work-Fort/Combine/internal/domain"
)

// shattered is the start of the first of two files with the same SHA-1, from
// https://shattered.io.
const shattered = `
	JVBERi0xLjMKJeLjz9MKCgoxIDAgb2JqCjw8L1dpZHRoIDIgMCBSL0hlaWdodCAzIDAgUi9UeXBlIDQgMCBSL1N1YnR5cGUgNSAwIFIvRmlsdG
	VyIDYgMCBSL0NvbG9yU3BhY2UgNyAwIFIvTGVuZ3RoIDggMCBSL0JpdHNQZXJDb21wb25lbnQgOD4+CnN0cmVhbQr/2P/+ACRTSEEtMSBpcyBk
	ZWFkISEhISGFL+wJIzl1nDmxocY8TJfh//4Bc0bckWa2fhGPApq2IbJWD/nKZ8yox/hbqEx5AwwrPeIY+G2zqQkB1d9FwU8m/t+z3DjpasIv57
	1yjw5FvOBG0jxXD+sUE5i7VS71oKgr4zH+pIA3uLXXHw4zLt+TrDUA603cDezBqGR5DHgsdiFWYN0wl5HQa9CvP5jNpLxGKbE=
`

func TestCollisionIsRefused(t *testing.T) {
	data, err := base64.StdEncoding.DecodeString(strings.NewReplacer("\n", "", "\t", "").Replace(shattered))
	if err != nil {
		t.Fatal(err)
	}
	h := sha1cd.New()
	h.Write(data[:192])
	if _, err := checkedSum(h); err != nil {
		t.Error(err)
	}
	h.Write(data[192:])
	_, err = checkedSum(h)
	wantErr(t, err, domain.ErrGitPackInvalid)
}
