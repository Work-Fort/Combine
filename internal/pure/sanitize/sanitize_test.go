package sanitize

import "testing"

func TestSanitizeRepo(t *testing.T) {
	cases := []struct {
		in, out string
	}{
		{"lower", "lower"},
		{"Upper", "Upper"},
		{"with/slash", "with/slash"},
		{"with.dot", "with.dot"},
		{"/with_forward_slash", "with_forward_slash"},
		{"withgitsuffix.git", "withgitsuffix"},
		{"with\x1b[31mcolor\x1b[0m.git", "withcolor"},
	}
	for _, c := range cases {
		t.Run(c.in, func(t *testing.T) {
			if got := Repo(c.in); got != c.out {
				t.Errorf("expected %q, got %q", c.out, got)
			}
		})
	}
}
