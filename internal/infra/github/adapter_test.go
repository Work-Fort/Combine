package github

import (
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// The default transport would reach private addresses, so there is no fallback.
func TestAdapterNeedsTransport(t *testing.T) {
	env := domain.ForgeEnv{CheckAPI: func(domain.ForgeAPI) error { return nil }}
	if _, err := (Adapter{}).NewForge(env); err == nil || !strings.Contains(err.Error(), "no transport") {
		t.Errorf("forge: %v", err)
	}
	if _, err := (Adapter{}).NewEvents(env); err == nil || !strings.Contains(err.Error(), "no transport") {
		t.Errorf("events: %v", err)
	}
}
