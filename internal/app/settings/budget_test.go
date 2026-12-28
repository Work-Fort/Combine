package settings

import "testing"

func TestParseWebBundleBudget(t *testing.T) {
	for in, want := range map[string]int64{
		"0": 0, "123": 123, "1KB": 1000, "100GiB": 100 << 30, "1.5 GiB": 3 << 29, "1EiB": 1 << 60,
	} {
		if got, err := ParseWebBundleBudget(in); err != nil || got != want {
			t.Errorf("ParseWebBundleBudget(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "-1", "big", "2EiB"} {
		if got, err := ParseWebBundleBudget(in); err == nil {
			t.Errorf("ParseWebBundleBudget(%q) = %d, want an error", in, got)
		}
	}
}
