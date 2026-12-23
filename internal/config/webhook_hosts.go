package config

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
)

// WebhookConfig is the configuration for sending webhooks.
type WebhookConfig struct {
	// InternalHosts are the lowercase hostnames that webhooks may reach on
	// private addresses, over mTLS. This is a security boundary, so it comes
	// only from the config file or the environment, never the database or API.
	InternalHosts []string
}

// internalHostsEnv is the list for the environment of hooks. No hosts are
// written as ",", which parses to an empty list: viper takes an empty variable
// as unset, and hooks would read the config file, which may have changed since
// the daemon checked it.
func (c WebhookConfig) internalHostsEnv() string {
	if len(c.InternalHosts) == 0 {
		return ","
	}
	return strings.Join(c.InternalHosts, ",")
}

var hostnameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// numericLabelRe matches a last label with which resolvers may read the whole
// name as an IPv4 address, such as 127.1 or 0x7f000001.
var numericLabelRe = regexp.MustCompile(`(^|\.)([0-9]+|0x[0-9a-f]*)$`)

// parseWebhookInternalHosts splits comma-separated entries and accepts only
// exact hostnames.
func parseWebhookInternalHosts(raw []string) ([]string, error) {
	var out []string
	for _, entry := range raw {
		for _, s := range strings.Split(entry, ",") {
			if s = strings.ToLower(strings.TrimSpace(s)); s == "" {
				continue
			}
			if err := checkWebhookInternalHost(s); err != nil {
				return nil, fmt.Errorf("invalid entry %q: %w", s, err)
			}
			out = append(out, s)
		}
	}
	return out, nil
}

func checkWebhookInternalHost(s string) error {
	if _, _, err := net.ParseCIDR(s); err == nil {
		return errors.New("address ranges are not allowed, only exact hostnames")
	}
	switch {
	case strings.Contains(s, "*"):
		return errors.New("wildcards are not allowed, only exact hostnames")
	case net.ParseIP(strings.Trim(s, "[]")) != nil, numericLabelRe.MatchString(s):
		return errors.New("IP addresses are not allowed, only exact hostnames")
	case len(s) > 253 || !hostnameRe.MatchString(s):
		return errors.New("must be an exact hostname, without a scheme, port or path")
	}
	return nil
}

// CheckWebhooks refuses internal webhook hosts without the client certificate
// that Combine presents to them.
func (c *Config) CheckWebhooks() error {
	if len(c.Webhook.InternalHosts) > 0 && (c.Hive.Cert == "" || c.Hive.Key == "") {
		return errors.New("webhook.internal_hosts requires the client certificate and key in hive.cert and hive.key")
	}
	return nil
}
