package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Normalize checks and cleans up a Config that was made without viper, as FromViper does
// for the daemon. It neither reads nor changes viper, flags or the environment.
//
// Relative paths are in DataPath, which must be absolute. Only the files for forge
// credentials must be absolute, because they must be outside of it.
func (c *Config) Normalize() error {
	if !filepath.IsAbs(c.DataPath) {
		return errors.New("the data directory must be an absolute path")
	}
	for _, p := range []*string{
		&c.OIDC.CACert, &c.OIDC.JWKSCacheFile, &c.Hive.Cert, &c.Hive.Key, &c.Hive.CACert,
		&c.PolicyFile, &c.SeedFile, &c.Upstream.TokenDir, &c.Upstream.CACert,
	} {
		if *p = strings.TrimSpace(*p); *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(c.DataPath, *p)
		}
	}
	for name, p := range map[string]*string{"key": &c.CredentialsKeyFile, "mark": &c.CredentialsMarkFile} {
		if *p = strings.TrimSpace(*p); *p != "" && !filepath.IsAbs(*p) {
			return fmt.Errorf("the %s file for forge credentials must be an absolute path", name)
		}
	}
	for _, s := range []*string{&c.OIDC.Issuer, &c.OIDC.JWKSURL, &c.OIDC.ClientID, &c.OIDC.GroupsClaim, &c.MTLS.SANSuffix, &c.Hive.URL, &c.Transfer.FortID} {
		*s = strings.TrimSpace(*s)
	}
	// In local mode the issuer may come from the database.
	if (c.OIDC.Issuer != "" || c.LocalMode) && c.OIDC.JWKSCacheFile == "" {
		c.OIDC.JWKSCacheFile = filepath.Join(c.DataPath, "oidc-jwks-cache.json")
	}
	c.HTTP.PublicURL = strings.TrimSuffix(strings.TrimSpace(c.HTTP.PublicURL), "/")

	var err error
	if c.HTTP.InternalURLs, err = parseInternalURLs(c.HTTP.InternalURLs); err != nil {
		return fmt.Errorf("internal URLs: %w", err)
	}
	if c.MTLS.PublicURL, err = parseMTLSPublicURL(c.MTLS.PublicURL); err != nil {
		return fmt.Errorf("mTLS public URL: %w", err)
	}
	if c.Webhook.InternalHosts, err = parseWebhookInternalHosts(c.Webhook.InternalHosts); err != nil {
		return fmt.Errorf("internal webhook hosts: %w", err)
	}
	if c.BootstrapAdmins, err = parseBootstrapPrincipals("bootstrap admin", "a subject or username", c.BootstrapAdmins); err != nil {
		return err
	}
	if c.BootstrapSuperAdmins, err = parseBootstrapPrincipals("bootstrap super admin", "an OIDC subject", c.BootstrapSuperAdmins); err != nil {
		return err
	}
	hosts := make([]string, 0, len(c.Upstream.AllowedHosts))
	for _, h := range c.Upstream.AllowedHosts {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			hosts = append(hosts, h)
		}
	}
	c.Upstream.AllowedHosts = hosts

	switch dsn := c.DB.DataSource; {
	case strings.HasPrefix(dsn, "postgres://"), strings.HasPrefix(dsn, "postgresql://"):
		c.DB.Driver = "postgres"
	case dsn != "" && !filepath.IsAbs(dsn) && !strings.HasPrefix(dsn, "file:") && !strings.HasPrefix(dsn, ":memory:"):
		c.DB.DataSource = filepath.Join(c.DataPath, dsn)
	}
	if c.LocalMode {
		c.StaticSettings = localModeSettings()
	}
	return nil
}
