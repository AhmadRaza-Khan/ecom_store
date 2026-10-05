package otel

import (
	"regexp"
	"strings"
)

// Redacted replaces values of sensitive keys entirely.
const Redacted = "[REDACTED]"

// sensitiveKeys are attribute keys whose values are always redacted, matched
// case-insensitively against the whole key or its last dotted segment.
var sensitiveKeys = map[string]struct{}{
	"password": {}, "password_confirmation": {}, "current_password": {}, "new_password": {},
	"token": {}, "access_token": {}, "refresh_token": {}, "id_token": {}, "api_key": {},
	"secret": {}, "client_secret": {}, "authorization": {}, "cookie": {}, "set-cookie": {},
	"card_number": {}, "pan": {}, "cvv": {}, "cvc": {}, "otp": {}, "totp": {}, "mfa_code": {},
	"recovery_code": {}, "private_key": {},
}

// piiPattern matches, in priority order: UUIDs (kept), JWTs, bearer tokens,
// emails, and digit runs (phones / card numbers). UUIDs come first so their
// all-digit segments are never mistaken for phone numbers.
var piiPattern = regexp.MustCompile(`(?i)` +
	`(\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b)` +
	`|(\beyJ[\w-]+\.[\w-]+\.[\w-]*)` +
	`|(\bbearer\s+[\w\-.~+/]+=*)` +
	`|([\w.%+\-]+@[\w\-]+(?:\.[\w\-]+)*\.[a-z]{2,})` +
	`|((?:\+|\b)\d(?:[ \-]?\d){7,18}\b)`)

// IsSensitiveKey reports whether values under key must be fully redacted.
func IsSensitiveKey(key string) bool {
	k := strings.ToLower(key)
	if _, ok := sensitiveKeys[k]; ok {
		return true
	}
	if i := strings.LastIndexByte(k, '.'); i >= 0 {
		_, ok := sensitiveKeys[k[i+1:]]
		return ok
	}
	return false
}

// Scrub masks PII inside free text: emails, phone numbers, card numbers,
// bearer tokens and JWTs.
func Scrub(s string) string {
	if s == "" {
		return s
	}
	return piiPattern.ReplaceAllStringFunc(s, func(m string) string {
		switch {
		case isUUID(m):
			return m
		case strings.HasPrefix(m, "eyJ"):
			return "[jwt]"
		case len(m) > 6 && strings.EqualFold(m[:6], "bearer"):
			return "Bearer [token]"
		case strings.Contains(m, "@"):
			return "[email]"
		default:
			return scrubDigits(m)
		}
	})
}

func isUUID(s string) bool {
	return len(s) == 36 && s[8] == '-' && s[13] == '-' && s[18] == '-' && s[23] == '-'
}

// scrubDigits classifies a digit run. Separated runs whose groups are shorter than
// 3 digits (dates like 2026-10-05) are left alone.
func scrubDigits(m string) string {
	groups := strings.FieldsFunc(m, func(r rune) bool { return r == ' ' || r == '-' })
	for i, g := range groups {
		if i == 0 && strings.HasPrefix(g, "+") {
			continue
		}
		if len(groups) > 1 && len(g) < 3 {
			return m
		}
	}
	var digits []byte
	for i := 0; i < len(m); i++ {
		if m[i] >= '0' && m[i] <= '9' {
			digits = append(digits, m[i])
		}
	}
	if len(digits) >= 13 && len(digits) <= 19 && luhn(digits) && !strings.HasPrefix(m, "+") {
		return "[card]"
	}
	return "[phone]"
}

func luhn(d []byte) bool {
	sum := 0
	double := false
	for i := len(d) - 1; i >= 0; i-- {
		n := int(d[i] - '0')
		if double {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
		double = !double
	}
	return sum%10 == 0
}
