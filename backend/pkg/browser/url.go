package browser

import (
	"errors"
	"net/url"
	"strings"
)

var errNonWebURL = errors.New("only http and https URLs can be opened")

// ValidateURL refuses everything but an http or https URL with a host: other schemes reach the
// browser's own files, settings and script runner.
func ValidateURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return errNonWebURL
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return nil
	default:
		return errNonWebURL
	}
}
