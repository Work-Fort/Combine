package config

import (
	"encoding/json"
	"fmt"
	"os"
)

// hookConfigEnv holds the daemon's whole config for its git hooks. The single
// variables can't carry it: viper takes an empty one as unset and falls back to
// the config file, which may have changed since the daemon checked it, or to
// the default.
const hookConfigEnv = EnvPrefix + "_HOOK_CONFIG"

func (c *Config) hookConfig() string {
	b, err := json.Marshal(c)
	if err != nil {
		return "" // FromDaemon refuses it
	}
	return string(b)
}

// FromDaemon returns the config that the daemon passed to this git hook, or nil
// if no daemon started it. Only the log path is the hook's own.
func FromDaemon() (*Config, error) {
	raw, ok := os.LookupEnv(hookConfigEnv)
	if !ok {
		return nil, nil
	}
	var cfg *Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", hookConfigEnv, err)
	}
	if cfg == nil {
		return nil, fmt.Errorf("%s: no config", hookConfigEnv)
	}
	if path := os.Getenv(envName("log.path")); path != "" {
		cfg.Log.Path = path
	}
	return cfg, nil
}
