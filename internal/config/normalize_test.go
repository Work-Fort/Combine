package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

// An embedded server must start from the same values as the daemon.
func TestDefaultConfigMatchesViper(t *testing.T) {
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, EnvPrefix+"_") {
			t.Setenv(k, "") // restores the variable after the test
			os.Unsetenv(k)
		}
	}
	reset := func() { viper.Reset(); changedFlags = nil; InitViper() }
	reset()
	t.Cleanup(reset)
	want, err := FromViper()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("COMBINE_DATA_PATH", "/elsewhere") // must not matter
	got := DefaultConfig()
	if err := got.Normalize(); err != nil {
		t.Fatal(err)
	}

	// FromViper adds the public URL to the origins, and makes some empty lists.
	want.HTTP.CORS.AllowedOrigins = want.HTTP.CORS.AllowedOrigins[1:]
	want.OIDC.Audiences, want.InitialAdminKeys, want.StaticSettings = nil, nil, nil
	want.Nexus.Authorities, want.Factory.Instances = nil, nil
	want.Transfer.Sources, want.Transfer.SourceIdentities, want.Transfer.Recipients = nil, nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("defaults:\n%+v\nviper:\n%+v", got, want)
	}
}

func TestNormalize(t *testing.T) {
	dir := t.TempDir()
	c := DefaultConfigAt(dir)
	c.DB.DataSource, c.OIDC.Issuer, c.Hive.Cert = "my.db", " https://id.example/ ", "hive.crt"
	c.HTTP.PublicURL, c.HTTP.InternalURLs = "https://git.example/", []string{"http://combine:1/"}
	c.Upstream.AllowedHosts = []string{" GitHub.com ", ""}
	c.LocalMode = true
	if err := c.Normalize(); err != nil {
		t.Fatal(err)
	}
	for _, f := range [][2]string{
		{c.DB.DataSource, filepath.Join(dir, "my.db")},
		{c.OIDC.Issuer, "https://id.example/"}, // tokens must match it exactly
		{c.OIDC.JWKSCacheFile, filepath.Join(dir, "oidc-jwks-cache.json")},
		{c.Hive.Cert, filepath.Join(dir, "hive.crt")},
		{c.HTTP.PublicURL, "https://git.example"},
		{strings.Join(c.HTTP.InternalURLs, " "), "http://combine:1"},
		{strings.Join(c.Upstream.AllowedHosts, " "), "github.com"},
	} {
		if f[0] != f[1] {
			t.Errorf("got %q, want %q", f[0], f[1])
		}
	}
	if len(c.StaticSettings) != 2 {
		t.Errorf("settings of local mode: %v", c.StaticSettings)
	}

	for _, dsn := range []string{"postgres://h/db", "/abs.db", "file:x.db"} {
		c := DefaultConfigAt(dir)
		c.DB.DataSource = dsn
		if err := c.Normalize(); err != nil || c.DB.DataSource != dsn {
			t.Errorf("%s became %s: %v", dsn, c.DB.DataSource, err)
		}
	}
	if err := DefaultConfigAt("relative").Normalize(); err == nil {
		t.Error("a relative data path was accepted")
	}
}
