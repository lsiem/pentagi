package browser

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

var (
	errNonWebURL = errors.New("only http and https URLs can be opened")
	errOwnHost   = errors.New("a loopback address is the browser's own host, not a target")
)

// ValidateURL refuses everything but an http or https URL with a host: other schemes reach the
// browser's own files, settings and script runner. A loopback host is refused too, since there
// the browser's DevTools endpoint lists every flow's page; this is the first line only, as a
// redirect or a name resolving to loopback passes it, and the driver blocks the endpoint itself.
func ValidateURL(raw string) error {
	u, err := parseWebURL(raw)
	if err != nil {
		return err
	}
	if ownHost(u.Hostname()) {
		return errOwnHost
	}
	return nil
}

func parseWebURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, errNonWebURL
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return u, nil
	default:
		return nil, errNonWebURL
	}
}

func ownHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		ip = parseLegacyIPv4(host)
	}
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

// parseLegacyIPv4 reads the forms a browser still accepts as an IPv4 address, such as 127.1,
// 2130706433 and 0x7f.0.0.1: one to four parts, each decimal, octal with a leading 0 or hex.
func parseLegacyIPv4(host string) net.IP {
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return nil
	}
	values := make([]uint64, len(parts))
	for i, part := range parts {
		v, ok := parseIPv4Part(part)
		if !ok {
			return nil
		}
		values[i] = v
	}
	var addr uint64
	for i, v := range values[:len(values)-1] {
		if v > 0xff {
			return nil
		}
		addr |= v << (8 * (3 - i))
	}
	last := values[len(values)-1]
	if last >= uint64(1)<<(8*(5-len(values))) {
		return nil
	}
	addr |= last
	return net.IPv4(byte(addr>>24), byte(addr>>16), byte(addr>>8), byte(addr))
}

func parseIPv4Part(part string) (uint64, bool) {
	base, digits := 10, part
	switch {
	case strings.HasPrefix(part, "0x"):
		base, digits = 16, part[2:]
	case len(part) > 1 && part[0] == '0':
		base, digits = 8, part[1:]
	}
	if strings.ContainsAny(digits, "_+-") {
		return 0, false
	}
	if digits == "" {
		return 0, base == 16
	}
	v, err := strconv.ParseUint(digits, base, 32)
	return v, err == nil
}
