// Package phone normalizes phone numbers to E.164 (specs 10 §1: many GCC
// buyers identify by phone, so phones are matched and unique per store).
package phone

import (
	"errors"
	"strings"

	"github.com/nyaruka/phonenumbers"
)

var ErrInvalid = errors.New("phone: not a valid phone number")

// Normalize parses raw ("+974 5555 1234", "00974 55551234", or a national
// number like "5555 1234" read in defaultRegion) and returns E.164
// ("+97455551234"). An empty input returns "" and no error.
func Normalize(raw, defaultRegion string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) > 32 {
		return "", ErrInvalid
	}
	if strings.HasPrefix(raw, "00") {
		raw = "+" + raw[2:]
	}
	region := strings.ToUpper(defaultRegion)
	if strings.HasPrefix(raw, "+") {
		region = ""
	}
	n, err := phonenumbers.Parse(raw, region)
	if err != nil || !phonenumbers.IsValidNumber(n) {
		return "", ErrInvalid
	}
	return phonenumbers.Format(n, phonenumbers.E164), nil
}

// Display formats an E.164 number for people: "+974 5555 1234".
func Display(e164 string) string {
	n, err := phonenumbers.Parse(e164, "")
	if err != nil {
		return e164
	}
	return phonenumbers.Format(n, phonenumbers.INTERNATIONAL)
}
