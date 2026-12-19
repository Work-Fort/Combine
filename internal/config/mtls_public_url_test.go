package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

func loadMTLSPublicURL(t *testing.T, env string, args ...string) (*Config, error) {
	t.Helper()
	reset := func() { viper.Reset(); changedFlags = nil; InitViper() }
	reset()
	t.Cleanup(reset)
	t.Setenv("COMBINE_DATA_PATH", t.TempDir())
	t.Setenv("COMBINE_MTLS_PUBLIC_URL", env)
	flags := pflag.NewFlagSet("daemon", pflag.ContinueOnError)
	flags.String("mtls-public-url", "", "")
	if err := flags.Parse(args); err != nil {
		t.Fatal(err)
	}
	BindDaemonFlags(flags)
	return FromViper()
}

func TestMTLSPublicURL(t *testing.T) {
	for name, c := range map[string]struct {
		env  string
		args []string
		want string
	}{
		"default":               {},
		"environment":           {env: " https://combine:23234/ ", want: "https://combine:23234"},
		"flag":                  {args: []string{"--mtls-public-url=https://[::1]:23234/git/"}, want: "https://[::1]:23234/git"},
		"flag over environment": {env: "https://a:1", args: []string{"--mtls-public-url=https://b:2"}, want: "https://b:2"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadMTLSPublicURL(t, c.env, c.args...)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.MTLS.PublicURL != c.want {
				t.Errorf("got %q, want %q", cfg.MTLS.PublicURL, c.want)
			}
			if env := "COMBINE_MTLS_PUBLIC_URL=" + c.want; !slices.Contains(cfg.Environ(), env) {
				t.Errorf("hooks do not get %q", env)
			}
			if c.want != "" && !slices.Contains(cfg.ServiceURLs(), c.want) {
				t.Errorf("ServiceURLs() = %q, without %q", cfg.ServiceURLs(), c.want)
			}
		})
	}
}

func TestInvalidMTLSPublicURL(t *testing.T) {
	for _, bad := range []string{
		"combine:23234", "//combine", "ftp://combine", "https://", "https://:23234", "https://combine:port",
		"https://me:hunter2@combine", "https://combine?a=b", "https://combine#a", "https://a,https://b",
	} {
		_, err := loadMTLSPublicURL(t, bad)
		if err == nil || !strings.HasPrefix(err.Error(), "COMBINE_MTLS_PUBLIC_URL: ") {
			t.Errorf("environment %q: err = %v", bad, err)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the error shows the password: %v", err)
		}
		if _, err := loadMTLSPublicURL(t, "", "--mtls-public-url="+bad); err == nil || !strings.HasPrefix(err.Error(), "--mtls-public-url: ") {
			t.Errorf("flag %q: err = %v", bad, err)
		}
	}
}

func TestLinkBaseURL(t *testing.T) {
	const public, internal, mtls = "https://combine.example", "http://combine:23232", "https://combine:23234"
	with := func(mtlsURL string) *Config {
		return &Config{
			HTTP: HTTPConfig{PublicURL: public, InternalURLs: []string{internal, mtls}},
			MTLS: MTLSConfig{PublicURL: mtlsURL},
		}
	}
	for name, c := range map[string]struct {
		cfg          *Config
		host         string
		viaMTLS      bool
		want         string
		wantFallback bool
	}{
		"mTLS URL first":                   {with(mtls), "combine:23232", true, mtls, false},
		"mTLS URL for any Host":            {with(mtls), "evil.example", true, mtls, false},
		"mTLS URL not for the main server": {with(mtls), "evil.example", false, public, false},
		"internal URL on the main server":  {with(mtls), "combine:23232", false, internal, false},
		"internal URL on mTLS":             {with(""), "combine:23234", true, mtls, false},
		"other internal URL on mTLS":       {with(""), "COMBINE:23232", true, internal, false},
		"public URL on mTLS":               {with(""), "127.0.0.1:23234", true, public, true},
		"public URL on the main server":    {with(""), "127.0.0.1:23232", false, public, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, fallback := c.cfg.LinkBaseURL(c.host, c.viaMTLS)
			if got != c.want || fallback != c.wantFallback {
				t.Errorf("LinkBaseURL(%q, %t) = %q, %t, want %q, %t", c.host, c.viaMTLS, got, fallback, c.want, c.wantFallback)
			}
		})
	}
}
