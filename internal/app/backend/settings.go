package backend

import (
	"context"
	"errors"
	"fmt"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// AllowKeyless returns whether or not keyless access is allowed.
func (b *Backend) AllowKeyless(ctx context.Context) bool {
	allow, _, err := b.allowKeyless().resolve(ctx)
	return err == nil && allow
}

// AnonAccess returns the level of anonymous access.
func (b *Backend) AnonAccess(ctx context.Context) domain.AccessLevel {
	level, _, err := b.anonAccess().resolve(ctx)
	if err != nil {
		return domain.NoAccess
	}
	return level
}

// ReportAccessSettings logs the access settings in force and where they come
// from. It fails if the database holds an unusable value that applies.
func (b *Backend) ReportAccessSettings(ctx context.Context) error {
	if err := b.allowKeyless().report(ctx, b.logger); err != nil {
		return err
	}
	return b.anonAccess().report(ctx, b.logger)
}

func (b *Backend) allowKeyless() accessSetting[bool] {
	return accessSetting[bool]{
		key: domain.SettingAllowKeyless, flag: "--allow-keyless",
		startup: b.cfg.Access.AllowKeyless, stored: b.store.GetAllowKeylessAccess, def: domain.DefaultAllowKeyless,
	}
}

func (b *Backend) anonAccess() accessSetting[domain.AccessLevel] {
	return accessSetting[domain.AccessLevel]{
		key: domain.SettingAnonAccess, flag: "--anon-access",
		startup: b.cfg.Access.AnonAccess, stored: b.store.GetAnonAccess, def: domain.DefaultAnonAccess,
	}
}

// accessSetting is a setting whose startup value wins over the database.
type accessSetting[T comparable] struct {
	key, flag string
	startup   *domain.StartupValue[T]
	stored    func(context.Context) (T, error)
	def       T
}

func (s accessSetting[T]) resolve(ctx context.Context) (T, domain.SettingSource, error) {
	if s.startup != nil {
		return s.startup.Value, s.startup.Source, nil
	}
	v, err := s.stored(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return s.def, domain.SettingFromDefault, nil
	}
	return v, domain.SettingFromDatabase, err
}

func (s accessSetting[T]) report(ctx context.Context, logger *log.Logger) error {
	value, source, err := s.resolve(ctx)
	if err != nil {
		return fmt.Errorf("read access setting from the database (%s overrides it): %w", s.flag, err)
	}
	logger.Info("access setting", "setting", s.key, "value", value, "source", source)

	if s.startup == nil {
		if source == domain.SettingFromDatabase && value != s.def {
			logger.Warn("access setting comes from the database: set "+s.flag+" instead", "setting", s.key, "value", value)
		}
		return nil
	}
	switch stored, err := s.stored(ctx); {
	case errors.Is(err, domain.ErrNotFound):
	case err != nil:
		logger.Warn(s.startup.Name+" overrides an unusable database value", "setting", s.key, "value", value, "err", err)
	case stored != value:
		logger.Warn(s.startup.Name+" overrides the database", "setting", s.key, "value", value, "database", stored)
	}
	return nil
}
