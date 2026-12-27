package jwk

import (
	"errors"
	"testing"

	"github.com/charmbracelet/keygen"

	"github.com/Work-Fort/Combine/internal/config"
)

func TestBadNewPair(t *testing.T) {
	_, err := NewPair(func() (*keygen.SSHKeyPair, error) { return config.KeyPair(nil) })
	if !errors.Is(err, config.ErrNilConfig) {
		t.Errorf("NewPair(nil) => %v, want %v", err, config.ErrNilConfig)
	}
}

func TestGoodNewPair(t *testing.T) {
	cfg := config.DefaultConfig()
	if _, err := NewPair(func() (*keygen.SSHKeyPair, error) { return config.KeyPair(cfg) }); err != nil {
		t.Errorf("NewPair(cfg) => _, %v, want nil error", err)
	}
}
