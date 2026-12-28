package config

import (
	"reflect"
	"testing"
)

func TestParseServices(t *testing.T) {
	got, err := parseServices("factory", []string{" f1 = https://a.example.test , f2=https://b.example.test/x=1", ""})
	want := map[string]string{"f1": "https://a.example.test", "f2": "https://b.example.test/x=1"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("services = %v, %v; want %v", got, err, want)
	}
	for _, bad := range []string{"https://a.example.test", "=https://a.example.test", "f1=", "f1=https://a,f1=https://b"} {
		if got, err := parseServices("factory", []string{bad}); err == nil {
			t.Errorf("%q = %v", bad, got)
		}
	}
}
