package config

import (
	"fmt"
	"strings"
)

// parseServices reads the values NAME=VALUE of an option, mostly URLs. The adapters check them.
func parseServices(option string, values []string) (map[string]string, error) {
	out := map[string]string{}
	for _, v := range values {
		for entry := range strings.SplitSeq(v, ",") { // the environment has them in one value
			if entry = strings.TrimSpace(entry); entry == "" {
				continue
			}
			name, url, _ := strings.Cut(entry, "=")
			name, url = strings.TrimSpace(name), strings.TrimSpace(url)
			if name == "" || url == "" {
				return nil, fmt.Errorf("--%s: want NAME=VALUE", option)
			}
			if _, twice := out[name]; twice {
				return nil, fmt.Errorf("--%s: %q is there twice", option, name)
			}
			out[name] = url
		}
	}
	return out, nil
}
