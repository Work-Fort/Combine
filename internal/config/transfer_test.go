package config

import (
	"maps"
	"testing"

	"github.com/spf13/viper"
)

func TestTransferSettings(t *testing.T) {
	load := func(env map[string]string) (*Config, error) {
		reset := func() { viper.Reset(); changedFlags = nil; InitViper() }
		reset()
		t.Cleanup(reset)
		t.Setenv("COMBINE_DATA_PATH", t.TempDir())
		for name, value := range env {
			t.Setenv(name, value)
		}
		return FromViper()
	}
	cfg, err := load(map[string]string{
		"COMBINE_TRANSFER_FORT_ID": "fort_b", "COMBINE_TRANSFER_SOURCES": "fort_a=https://a.example.test", "COMBINE_TRANSFER_SOURCE_IDENTITIES": "fort_a=me",
		"COMBINE_TRANSFER_RECIPIENTS": "fort_a=combine-a,fort_c=combine-c", "COMBINE_TRANSFER_CERT": "/c", "COMBINE_TRANSFER_KEY": "/k",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Transfer
	if got.FortID != "fort_b" || got.Sources["fort_a"] != "https://a.example.test" || got.SourceIdentities["fort_a"] != "me" || got.Cert != "/c" || got.Key != "/k" ||
		!maps.Equal(got.Recipients, map[string]string{"fort_a": "combine-a", "fort_c": "combine-c"}) {
		t.Errorf("transfer = %+v", got)
	}
	if _, err := load(map[string]string{"COMBINE_TRANSFER_RECIPIENTS": "fort_a"}); err == nil {
		t.Error("accepted a recipient without a name")
	}
}
