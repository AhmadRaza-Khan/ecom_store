package tenancy

import (
	"errors"
	"net"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

var ErrInvalidHost = errors.New("tenancy: invalid host")

var hostProfile = idna.New(
	idna.MapForLookup(),
	idna.BidiRule(),
	idna.ValidateLabels(true),
	idna.StrictDomainName(true),
	idna.VerifyDNSLength(true),
)

// NormalizeHost turns a Host header into the canonical domains_index key:
// lowercase ASCII (IDNs as punycode), no port, no trailing dot. IP literals,
// empty labels and anything that is not a valid DNS name are rejected.
func NormalizeHost(raw string) (string, error) {
	h := raw
	if h == "" || len(h) > 300 || !utf8.ValidString(h) {
		return "", ErrInvalidHost
	}
	if strings.HasPrefix(h, "[") {
		return "", ErrInvalidHost // IPv6 literal
	}
	if strings.Contains(h, ":") {
		host, port, err := net.SplitHostPort(h)
		if err != nil || port == "" || !isDigits(port) {
			return "", ErrInvalidHost
		}
		h = host
	}
	h = strings.TrimSuffix(h, ".")
	if h == "" || net.ParseIP(h) != nil {
		return "", ErrInvalidHost
	}
	ascii, err := hostProfile.ToASCII(h)
	if err != nil {
		return "", ErrInvalidHost
	}
	ascii = strings.ToLower(ascii)
	// The canonical form must itself be valid and stable, otherwise one host could
	// map to a key that never resolves the same way twice.
	if again, err := hostProfile.ToASCII(ascii); err != nil || again != ascii {
		return "", ErrInvalidHost
	}
	if !strings.Contains(ascii, ".") || len(ascii) > 253 || net.ParseIP(ascii) != nil {
		return "", ErrInvalidHost
	}
	for _, label := range strings.Split(ascii, ".") {
		if !validLabel(label) {
			return "", ErrInvalidHost
		}
	}
	return ascii, nil
}

func validLabel(l string) bool {
	if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for i := 0; i < len(l); i++ {
		if !isLDH(l[i]) {
			return false
		}
	}
	return true
}

// isLDH reports whether c is a lowercase letter, digit or hyphen.
func isLDH(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-'
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
