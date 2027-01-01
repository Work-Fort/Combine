package runtime

import (
	"fmt"

	"github.com/Work-Fort/Combine/internal/app/receipts"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/factory"
	"github.com/Work-Fort/Combine/internal/infra/nexus"
)

// newReceipts connects build receipts to the configured Nexus and Factory instances.
// Without any, nobody sees a receipt or image.
func newReceipts(cfg *config.Config, store domain.Store) (*receipts.Service, error) {
	jobs, err := nexus.New(nexus.Config{Authorities: cfg.Nexus.Authorities, CertFile: cfg.Nexus.Cert, KeyFile: cfg.Nexus.Key, CACertFile: cfg.Nexus.CACert})
	if err != nil {
		return nil, fmt.Errorf("configure nexus: %w", err)
	}
	factories, err := factory.New(factory.Config{Factories: cfg.Factory.Instances, CACertFile: cfg.Factory.CACert})
	if err != nil {
		return nil, fmt.Errorf("configure factory: %w", err)
	}
	return receipts.New(receipts.Config{Store: store, Jobs: jobs, Factories: factories}), nil
}
