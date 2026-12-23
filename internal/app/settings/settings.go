// Package settings manages the operational server settings that administrators
// change while the daemon runs.
package settings

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/log/v2"
	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

const applyTimeout = 10 * time.Second

// Setting is a managed setting and its current value.
type Setting struct {
	Definition
	Value  string
	Source domain.SettingSource
	// Invalid explains why a value found in the database is unusable, which
	// only happens if it was not saved through Service.
	Invalid error
}

// Service reads and changes settings. The database wins over the values given
// at startup, which win over the defaults.
type Service struct {
	store  domain.Store
	static map[string]domain.StaticSetting
	logger *log.Logger
	// tokenDir is where upstream token files must be. See WithUpstreamTokenDir.
	tokenDir string

	// mu serializes changes, so listeners see them in order.
	mu        sync.Mutex
	listeners []func()
	applied   map[string]string
	lastErr   string
}

// New returns a Service. static holds the values given at startup by key.
func New(store domain.Store, static map[string]domain.StaticSetting, logger *log.Logger) *Service {
	return &Service{store: store, static: static, logger: logger}
}

// WithUpstreamTokenDir sets the only directory that upstream token files may be
// in, apart from those given at startup. Without it no others are allowed. It
// is a startup option on purpose: whoever may change settings must not be able
// to have other files of the server sent as a credential.
func (s *Service) WithUpstreamTokenDir(dir string) *Service {
	s.tokenDir = dir
	return s
}

// checkTokenPath returns an error if a token file is neither in the token
// directory nor given at startup.
func (s *Service) checkTokenPath(path string) error {
	err := domain.CheckUpstreamTokenPath(path, s.tokenDir)
	if err == nil {
		return nil
	}
	static, parseErr := domain.ParseUpstreamTokenFiles(s.static[domain.SettingUpstreamTokenFiles].Value, "")
	if parseErr == nil && slices.Contains(static.Paths(), path) {
		return nil
	}
	return err
}

// checkTokenFiles checks every path of a registry.
func (s *Service) checkTokenFiles(value string) error {
	files, err := domain.ParseUpstreamTokenFiles(value, "")
	if err != nil {
		return err
	}
	for _, path := range files.Paths() {
		if err := s.checkTokenPath(path); err != nil {
			return err
		}
	}
	return nil
}

// UpstreamTokenFile returns the token file of an upstream owner, or "" if
// there is none. It fails if the registry is unusable or the file is not
// allowed, rather than picking another owner's token. A file that is not
// allowed does not affect other owners.
func (s *Service) UpstreamTokenFile(ctx context.Context, owner string) (string, error) {
	const key = domain.SettingUpstreamTokenFiles
	set, err := s.Get(ctx, key)
	if err != nil {
		return "", err
	}
	if set.Invalid != nil {
		return "", fmt.Errorf("setting %s in the database is invalid: %w", key, set.Invalid)
	}
	files, err := domain.ParseUpstreamTokenFiles(set.Value, "")
	if err != nil {
		return "", fmt.Errorf("setting %s: %w", key, err)
	}
	path := files.For(owner)
	if path == "" {
		return "", nil
	}
	if err := s.checkTokenPath(path); err != nil {
		s.logger.Error("skipping upstream token file", "setting", key, "owner", owner, "err", err)
		return "", fmt.Errorf("setting %s: %w", key, err)
	}
	return path, nil
}

// Get returns a managed setting, or ErrNotFound for any other key.
func (s *Service) Get(ctx context.Context, key string) (Setting, error) {
	def, err := definition(key)
	if err != nil {
		return Setting{}, err
	}
	if static, ok := s.static[key]; ok && static.Source == domain.SettingFromDefault {
		def.Default = static.Value
	}
	raw, err := s.store.GetSetting(ctx, key)
	if errors.Is(err, domain.ErrNotFound) {
		return s.fallback(def), nil
	}
	if err != nil {
		return Setting{}, fmt.Errorf("read setting %s: %w", key, err)
	}
	set := Setting{Definition: def, Value: raw, Source: domain.SettingFromDatabase}
	if v, err := def.parse(strings.TrimSpace(raw)); err != nil {
		set.Invalid = err
	} else {
		set.Value = v
	}
	return set, nil
}

func (s *Service) fallback(def Definition) Setting {
	if static, ok := s.static[def.Key]; ok {
		return Setting{Definition: def, Value: static.Value, Source: static.Source}
	}
	return Setting{Definition: def, Value: def.Default, Source: domain.SettingFromDefault}
}

// Usable returns the value of a setting. If the one in the database is
// invalid, it logs that and returns the startup value or the default.
func (s *Service) Usable(ctx context.Context, key string) (string, error) {
	set, err := s.Get(ctx, key)
	if err != nil {
		return "", err
	}
	if set.Invalid != nil {
		fallback := s.fallback(set.Definition)
		s.logger.Error("ignoring invalid setting in the database", "setting", key, "value", set.Value, "err", set.Invalid, "using", fallback.Value)
		return fallback.Value, nil
	}
	return set.Value, nil
}

// List returns every managed setting.
func (s *Service) List(ctx context.Context) ([]Setting, error) {
	out := make([]Setting, 0, len(definitions))
	for _, def := range definitions {
		set, err := s.Get(ctx, def.Key)
		if err != nil {
			return nil, err
		}
		out = append(out, set)
	}
	return out, nil
}

// Set validates values, then saves them and who changed them in one
// transaction. Running jobs have been rescheduled when it returns.
func (s *Service) Set(ctx context.Context, actor domain.SettingActor, values map[string]string) error {
	parsed := make(map[string]string, len(values))
	for key, raw := range values {
		def, err := definition(key)
		if err != nil {
			return err
		}
		v, err := def.parse(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("%w: %s: %w", domain.ErrInvalidSetting, key, err)
		}
		if key == domain.SettingUpstreamTokenFiles {
			if err := s.checkTokenFiles(v); err != nil {
				return fmt.Errorf("%w: %s: %w", domain.ErrInvalidSetting, key, err)
			}
		}
		parsed[key] = v
	}
	return s.save(ctx, actor, parsed, false)
}

// Import saves a value given at startup, unless the database has one already.
func (s *Service) Import(ctx context.Context, actor domain.SettingActor, key, value string) error {
	def, err := definition(key)
	if err != nil {
		return err
	}
	v, err := def.parse(strings.TrimSpace(value))
	if err != nil {
		return fmt.Errorf("%w: %s: %w", domain.ErrInvalidSetting, key, err)
	}
	return s.save(ctx, actor, map[string]string{key: v}, true)
}

// save stores parsed values and who changed them in one transaction, then
// applies them. With onlyNew it leaves settings alone that have a value.
func (s *Service) save(ctx context.Context, actor domain.SettingActor, parsed map[string]string, onlyNew bool) error {
	keys := slices.Sorted(maps.Keys(parsed))

	s.mu.Lock()
	defer s.mu.Unlock()
	var saved []string
	if err := s.store.Transaction(ctx, func(tx domain.Store) error {
		saved = nil
		for _, key := range keys {
			old, err := tx.GetSetting(ctx, key)
			if err != nil && !errors.Is(err, domain.ErrNotFound) {
				return err
			}
			if onlyNew && err == nil {
				continue
			}
			if err := tx.SetSetting(ctx, key, parsed[key]); err != nil {
				return err
			}
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			if err := tx.CreateSettingChange(ctx, &domain.SettingChange{
				ID: id.String(), Key: key, Actor: actor, OldValue: old, NewValue: parsed[key], CreatedAt: time.Now(),
			}); err != nil {
				return err
			}
			saved = append(saved, key)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("save settings: %w", err)
	}
	for _, key := range saved {
		s.logger.Info("setting changed", "setting", key, "value", parsed[key], "by", actor.Name)
	}

	// The change is saved, so apply it even if the caller has gone away.
	applyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), applyTimeout)
	defer cancel()
	s.refresh(applyCtx)
	return nil
}

// Changes returns up to limit changes, newest first.
func (s *Service) Changes(ctx context.Context, limit int) ([]*domain.SettingChange, error) {
	return s.store.ListSettingChanges(ctx, limit)
}

// OnChange registers fn to be called after settings changed. It must not block
// or call Set.
func (s *Service) OnChange(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, fn)
}

// Watch applies changes made by other processes, such as combine admin on the
// same host or another daemon on the same database, until ctx is done.
func (s *Service) Watch(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		s.mu.Lock()
		s.refresh(ctx)
		s.mu.Unlock()
	}
}

// refresh calls the listeners if the stored values differ from those last
// seen. The caller holds mu.
func (s *Service) refresh(ctx context.Context) {
	stored := make(map[string]string, len(definitions))
	for _, def := range definitions {
		v, err := s.store.GetSetting(ctx, def.Key)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			if ctx.Err() == nil && err.Error() != s.lastErr {
				s.logger.Error("failed to read settings, changes are applied once this works again", "err", err)
				s.lastErr = err.Error()
			}
			return
		}
		stored[def.Key] = v
	}
	s.lastErr = ""
	if s.applied != nil && maps.Equal(stored, s.applied) {
		return
	}
	s.applied = stored
	for _, fn := range s.listeners {
		fn()
	}
}
