package domain

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// SettingUpstreamTokenFiles is the registry of upstream owners (GitHub orgs and
// users) and the token file of each. It holds paths only, never tokens.
const SettingUpstreamTokenFiles = "upstream_token_files"

// UpstreamTokenFiles says which token file to use for the repositories of an
// upstream owner.
type UpstreamTokenFiles struct {
	// Default is used for owners without an entry. It may be empty.
	Default string
	// Owners maps a lowercased owner, the first URL path segment, to its file.
	Owners map[string]string
}

// ParseUpstreamTokenFiles parses a comma-separated list where each entry is
// OWNER=PATH, matched case-insensitively, or a bare PATH for the default.
// Relative paths resolve against baseDir; without one they are refused.
// For example:
//
//	Work-Fort=/run/secrets/gh-work-fort,/run/secrets/gh-default
func ParseUpstreamTokenFiles(raw, baseDir string) (UpstreamTokenFiles, error) {
	var out UpstreamTokenFiles
	resolve := func(p string) (string, error) {
		if !filepath.IsAbs(p) {
			if baseDir == "" {
				return "", fmt.Errorf("token file %q must be an absolute path", p)
			}
			p = filepath.Join(baseDir, p)
		}
		return filepath.Clean(p), nil
	}
	// Entries are trimmed, so a YAML block or a list wrapped after its commas
	// still works; a line break inside one entry is refused.
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.ContainsAny(entry, "\x00\r\n") {
			return UpstreamTokenFiles{}, fmt.Errorf("entry %q must be a single line", entry)
		}
		owner, path, hasOwner := strings.Cut(entry, "=")
		if !hasOwner {
			if out.Default != "" {
				return UpstreamTokenFiles{}, fmt.Errorf("multiple default token files (%q, %q)", out.Default, entry)
			}
			def, err := resolve(entry)
			if err != nil {
				return UpstreamTokenFiles{}, err
			}
			out.Default = def
			continue
		}
		owner = strings.ToLower(strings.TrimSpace(owner))
		path = strings.TrimSpace(path)
		if owner == "" || path == "" || strings.ContainsAny(owner, "/ \t") {
			return UpstreamTokenFiles{}, fmt.Errorf("invalid OWNER=PATH entry %q", entry)
		}
		if _, dup := out.Owners[owner]; dup {
			return UpstreamTokenFiles{}, fmt.Errorf("duplicate entry for owner %q", owner)
		}
		file, err := resolve(path)
		if err != nil {
			return UpstreamTokenFiles{}, err
		}
		if out.Owners == nil {
			out.Owners = make(map[string]string)
		}
		out.Owners[owner] = file
	}
	return out, nil
}

// For returns the token file of an owner, or "" if there is none.
func (f UpstreamTokenFiles) For(owner string) string {
	if p, ok := f.Owners[strings.ToLower(owner)]; ok {
		return p
	}
	return f.Default
}

// String returns the form that ParseUpstreamTokenFiles accepts, with owners in
// alphabetical order and the default last.
func (f UpstreamTokenFiles) String() string {
	parts := make([]string, 0, len(f.Owners)+1)
	for _, owner := range slices.Sorted(maps.Keys(f.Owners)) {
		parts = append(parts, owner+"="+f.Owners[owner])
	}
	if f.Default != "" {
		parts = append(parts, f.Default)
	}
	return strings.Join(parts, ",")
}
