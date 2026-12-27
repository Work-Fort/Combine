package domain

import (
	"errors"
	"net/url"
)

// CheckHTTPURL verifies that raw is an absolute http or https URL. Errors don't
// quote it.
func CheckHTTPURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be an http or https URL")
	}
	return nil
}
