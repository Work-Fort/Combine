package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

func loadInternalURLs(t *testing.T, env string, args ...string) (*Config, error) {
	t.Helper()
	reset := func() { viper.Reset(); changedFlags = nil; InitViper() }
	reset()
	t.Cleanup(reset)
	t.Setenv("COMBINE_DATA_PATH", t.TempDir())
	t.Setenv("COMBINE_HTTP_INTERNAL_URLS", env)
	flags := pflag.NewFlagSet("daemon", pflag.ContinueOnError)
	flags.StringSlice("http-internal-urls", nil, "")
	if err := flags.Parse(args); err != nil {
		t.Fatal(err)
	}
	BindDaemonFlags(flags)
	return FromViper()
}

func TestInternalURLs(t *testing.T) {
	for name, c := range map[string]struct {
		env  string
		args []string
		want []string
	}{
		"default":               {},
		"environment":           {env: "http://combine:23232/, https://b/git/", want: []string{"http://combine:23232", "https://b/git"}},
		"flag":                  {args: []string{"--http-internal-urls=http://a,http://b", "--http-internal-urls=http://[::1]:1"}, want: []string{"http://a", "http://b", "http://[::1]:1"}},
		"flag over environment": {env: "http://a", args: []string{"--http-internal-urls=http://b"}, want: []string{"http://b"}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadInternalURLs(t, c.env, c.args...)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cfg.HTTP.InternalURLs, c.want) {
				t.Errorf("got %q, want %q", cfg.HTTP.InternalURLs, c.want)
			}
			if env := "COMBINE_HTTP_INTERNAL_URLS=" + strings.Join(c.want, ","); !slices.Contains(cfg.Environ(), env) {
				t.Errorf("hooks do not get %q", env)
			}
		})
	}
}

func TestInvalidInternalURLs(t *testing.T) {
	for _, bad := range []string{
		"combine:23232", "combine", "//combine", "ftp://combine", "http://", "http://:23232", "http:combine",
		"http://combine:port", "http://me:hunter2@combine", "http://combine?", "http://combine?a=b", "http://combine#", "http://combine/#a",
	} {
		_, err := loadInternalURLs(t, "http://good,"+bad)
		if err == nil || !strings.HasPrefix(err.Error(), "COMBINE_HTTP_INTERNAL_URLS: entry 2 ") {
			t.Errorf("environment %q: err = %v", bad, err)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the error shows the password: %v", err)
		}
		if _, err := loadInternalURLs(t, "", "--http-internal-urls="+bad); err == nil || !strings.HasPrefix(err.Error(), "--http-internal-urls: entry 1 ") {
			t.Errorf("flag %q: err = %v", bad, err)
		}
	}
}

func TestBaseURL(t *testing.T) {
	const public = "http://127.0.0.1:8080"
	c := HTTPConfig{PublicURL: public, InternalURLs: []string{
		"http://Combine:23232", "http://plain", "https://secure:443/git", "http://[::1]:23232",
	}}
	for host, want := range map[string]string{
		"combine:23232":         "http://Combine:23232",
		"COMBINE:23232":         "http://Combine:23232",
		"plain":                 "http://plain",
		"plain:80":              "http://plain",
		"secure":                "https://secure:443/git",
		"secure:443":            "https://secure:443/git",
		"[::1]:23232":           "http://[::1]:23232",
		"127.0.0.1:8080":        public,
		"combine":               public,
		"combine:80":            public,
		"plain:443":             public,
		"secure:80":             public,
		"evil.example":          public,
		"combine.evil:23232":    public,
		"evil@combine:23232":    public,
		"combine:23232@evil":    public,
		"combine:23232/../evil": public,
		"":                      public,
	} {
		if got, _ := (&Config{HTTP: c}).LinkBaseURL(host, false); got != want {
			t.Errorf("BaseURL(%q) = %q, want %q", host, got, want)
		}
	}
	if got, _ := (&Config{HTTP: HTTPConfig{PublicURL: public}}).LinkBaseURL("combine:23232", false); got != public {
		t.Errorf("without internal URLs: %q", got)
	}
}

// Hosts of service URLs never go through the upstream proxy.
func TestServiceURLsIncludeInternalURLs(t *testing.T) {
	cfg, err := loadInternalURLs(t, "http://combine:23232,https://combine.example/git")
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.ServiceURLs()
	for _, want := range []string{cfg.HTTP.PublicURL, "http://combine:23232", "https://combine.example/git"} {
		if !slices.Contains(got, want) {
			t.Errorf("ServiceURLs() = %q, without %q", got, want)
		}
	}
}
