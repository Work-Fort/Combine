package revisionsource

import (
	"errors"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// How it asks a source is tested with the contract in httpapi.
func TestConfig(t *testing.T) {
	ids := map[string]string{"a": "me"}
	for name, cfg := range map[string]Config{
		"plain HTTP":       {Sources: map[string]string{"a": "http://a.test"}, Identities: ids, CertFile: "c", KeyFile: "k"},
		"credentials":      {Sources: map[string]string{"a": "https://u:p@a.test"}, Identities: ids, CertFile: "c", KeyFile: "k"},
		"query":            {Sources: map[string]string{"a": "https://a.test?x=1"}, Identities: ids, CertFile: "c", KeyFile: "k"},
		"no identity":      {Sources: map[string]string{"a": "https://a.test"}, CertFile: "c", KeyFile: "k"},
		"identity alone":   {Identities: ids, CertFile: "c", KeyFile: "k"},
		"no client secret": {Sources: map[string]string{"a": "https://a.test"}, Identities: ids},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Principal("a"); !errors.Is(err, domain.ErrTransferPeer) {
		t.Errorf("unknown source: %v", err)
	}
	if _, err := c.Offer(t.Context(), "a", "o"); !errors.Is(err, domain.ErrTransferPeer) {
		t.Errorf("unknown source: %v", err)
	}
}
